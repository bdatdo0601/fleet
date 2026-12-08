package com.fleet.charm

import android.content.Context
import android.util.Log
import nebulanet.Nebulanet
import org.json.JSONObject
import java.io.File

data class CharmConfig(
    val deviceName: String,
    val baseUrl: String,
    val channel: String,
    val tlsCaPem: String,
    val nebulaConfigYaml: String,
) {
    fun resolveNebulaYaml(privateKeyPem: String): String {
        if (!nebulaConfigYaml.contains("__PRIVATE_KEY__")) {
            return nebulaConfigYaml
        }
        val indented = privateKeyPem.trim().lines().joinToString("\n") { "    $it" }
        return nebulaConfigYaml.replace("__PRIVATE_KEY__", "|\n$indented")
    }
}

data class LocalKeypair(
    val publicKeyPem: String,
    val privateKeyPem: String,
)

object CharmConfigStore {
    private const val TAG = "FleetCharm"
    private const val CONFIG_FILE = "charm_config.json"
    private const val KEYPAIR_FILE = "keypair.json"

    fun ensureKeypair(context: Context): LocalKeypair {
        val file = File(context.filesDir, KEYPAIR_FILE)
        if (file.exists()) {
            runCatching {
                val obj = JSONObject(file.readText())
                val pub = obj.optString("public_key_pem", "")
                val priv = obj.optString("private_key_pem", "")
                if (pub.isNotBlank() && priv.isNotBlank()) {
                    logPublicKey(pub)
                    return LocalKeypair(pub, priv)
                }
            }
        }
        val generated = Nebulanet.generateKeypair()
        val kp = LocalKeypair(
            publicKeyPem = generated.publicKeyPEM.trim(),
            privateKeyPem = generated.privateKeyPEM.trim(),
        )
        val obj = JSONObject()
            .put("public_key_pem", kp.publicKeyPem)
            .put("private_key_pem", kp.privateKeyPem)
        file.writeText(obj.toString(2))
        logPublicKey(kp.publicKeyPem)
        return kp
    }

    fun loadConfig(context: Context): CharmConfig? {
        val candidates = listOfNotNull(
            File(context.filesDir, CONFIG_FILE),
            context.getExternalFilesDir(null)?.let { File(it, CONFIG_FILE) },
        )
        for (file in candidates) {
            if (!file.exists() || !file.isFile) continue
            val parsed = runCatching { parseConfig(file.readText()) }.getOrNull()
            if (parsed != null) return parsed
        }
        return null
    }

    private fun parseConfig(raw: String): CharmConfig? {
        val obj = JSONObject(raw)
        val baseUrl = obj.optString("base_url", "").trim().trimEnd('/')
        val nebulaYaml = obj.optString("nebula_config_yaml", "").trim()
        if (baseUrl.isEmpty() || nebulaYaml.isEmpty()) return null
        return CharmConfig(
            deviceName = obj.optString("device_name", "pw3-charm").ifBlank { "pw3-charm" },
            baseUrl = baseUrl,
            channel = obj.optString("channel", "general").ifBlank { "general" },
            tlsCaPem = obj.optString("tls_ca_pem", "").trim(),
            nebulaConfigYaml = nebulaYaml,
        )
    }

    fun logPublicKey(pubPem: String) {
        Log.i(TAG, "=== DEVICE NEBULA PUBLIC KEY (paste into `fleet approve-mobile pw3-charm`) ===")
        for (line in pubPem.trim().lines()) {
            Log.i(TAG, line)
        }
        Log.i(TAG, "=== END DEVICE PUBLIC KEY ===")
    }
}
