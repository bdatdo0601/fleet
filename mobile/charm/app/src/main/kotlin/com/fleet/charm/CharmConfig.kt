package com.fleet.charm

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Log
import nebulanet.Nebulanet
import org.json.JSONObject
import java.io.File
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.KeyStore
import java.util.Base64
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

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

interface KeypairCipher {
    fun encrypt(plaintext: ByteArray): ByteArray
    fun decrypt(payload: ByteArray): ByteArray
}

class AesGcmKeypairCipher(
    private val secretKeyProvider: () -> SecretKey,
) : KeypairCipher {
    override fun encrypt(plaintext: ByteArray): ByteArray {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, secretKeyProvider())
        val iv = cipher.iv
        require(iv != null && iv.size in MIN_IV_BYTES..MAX_IV_BYTES) {
            "Unexpected GCM IV length: ${iv?.size ?: 0}"
        }
        val ciphertext = cipher.doFinal(plaintext)
        return ByteArray(1 + iv.size + ciphertext.size).apply {
            this[0] = iv.size.toByte()
            System.arraycopy(iv, 0, this, 1, iv.size)
            System.arraycopy(ciphertext, 0, this, 1 + iv.size, ciphertext.size)
        }
    }

    override fun decrypt(payload: ByteArray): ByteArray {
        require(payload.size > 1) { "Truncated encrypted keypair payload" }
        val ivLen = payload[0].toInt() and 0xFF
        require(ivLen in MIN_IV_BYTES..MAX_IV_BYTES && payload.size > 1 + ivLen) {
            "Invalid encrypted keypair header"
        }
        val iv = payload.copyOfRange(1, 1 + ivLen)
        val ciphertext = payload.copyOfRange(1 + ivLen, payload.size)
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.DECRYPT_MODE, secretKeyProvider(), GCMParameterSpec(GCM_TAG_BITS, iv))
        return cipher.doFinal(ciphertext)
    }

    companion object {
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        private const val GCM_TAG_BITS = 128
        private const val MIN_IV_BYTES = 12
        private const val MAX_IV_BYTES = 32
    }
}

class AndroidKeystoreKeypairCipher(
    private val alias: String = KEYSTORE_ALIAS,
) : KeypairCipher {
    private val delegate = AesGcmKeypairCipher { getOrCreateKey() }

    override fun encrypt(plaintext: ByteArray): ByteArray = delegate.encrypt(plaintext)

    override fun decrypt(payload: ByteArray): ByteArray = delegate.decrypt(payload)

    private fun getOrCreateKey(): SecretKey {
        val ks = KeyStore.getInstance(ANDROID_KEYSTORE).apply { load(null) }
        val existing = (ks.getEntry(alias, null) as? KeyStore.SecretKeyEntry)?.secretKey
        if (existing != null) return existing

        val keyGen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, ANDROID_KEYSTORE)
        val spec = KeyGenParameterSpec.Builder(
            alias,
            KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
        )
            .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
            .setKeySize(256)
            .build()
        keyGen.init(spec)
        return keyGen.generateKey()
    }

    companion object {
        private const val ANDROID_KEYSTORE = "AndroidKeyStore"
        private const val KEYSTORE_ALIAS = "fleet_charm_nebula_keypair_v1"
    }
}

object CharmConfigStore {
    private const val TAG = "FleetCharm"
    private const val CONFIG_FILE = "charm_config.json"
    private const val KEYPAIR_FILE = "keypair.json"
    private const val ENCRYPTED_FORMAT_VERSION = 1

    fun ensureKeypair(context: Context): LocalKeypair {
        return ensureKeypairInDir(
            filesDir = context.filesDir,
            cipher = AndroidKeystoreKeypairCipher(),
        )
    }

    internal fun ensureKeypairInDir(
        filesDir: File,
        cipher: KeypairCipher,
        generator: () -> LocalKeypair = {
            val generated = Nebulanet.generateKeypair()
            LocalKeypair(
                publicKeyPem = generated.publicKeyPEM.trim(),
                privateKeyPem = generated.privateKeyPEM.trim(),
            )
        },
        logPublicKeyFn: (String) -> Unit = ::logPublicKey,
        logWarningFn: (String, Throwable?) -> Unit = { msg, err -> Log.w(TAG, msg, err) },
    ): LocalKeypair {
        filesDir.mkdirs()
        val file = File(filesDir, KEYPAIR_FILE)
        if (file.exists()) {
            val loaded = runCatching {
                readExistingKeypair(file, cipher)
            }.onFailure { err ->
                logWarningFn("Failed to load encrypted keypair; rotating keypair", err)
            }.getOrNull()
            if (loaded != null) {
                logPublicKeyFn(loaded.publicKeyPem)
                return loaded
            }
        }

        val kp = generator()
        writeEncryptedKeypairAtomic(file, kp, cipher)
        logPublicKeyFn(kp.publicKeyPem)
        return kp
    }

    private fun readExistingKeypair(file: File, cipher: KeypairCipher): LocalKeypair? {
        val obj = JSONObject(file.readText(StandardCharsets.UTF_8))
        val encoded = obj.optString("ciphertext", "")
        if (encoded.isNotBlank()) {
            val version = obj.optInt("version", 0)
            require(version == ENCRYPTED_FORMAT_VERSION) { "Unsupported keypair version: $version" }
            val decrypted = cipher.decrypt(Base64.getDecoder().decode(encoded))
            val inner = JSONObject(String(decrypted, StandardCharsets.UTF_8))
            return extractKeypair(inner)
        }

        // Migrate legacy plaintext keypair.json to Keystore-encrypted format in place.
        val legacy = extractKeypair(obj) ?: return null
        writeEncryptedKeypairAtomic(file, legacy, cipher)
        return legacy
    }

    private fun extractKeypair(obj: JSONObject): LocalKeypair? {
        val pub = obj.optString("public_key_pem", "").trim()
        val priv = obj.optString("private_key_pem", "").trim()
        if (pub.isBlank() || priv.isBlank()) return null
        return LocalKeypair(publicKeyPem = pub, privateKeyPem = priv)
    }

    private fun writeEncryptedKeypairAtomic(file: File, kp: LocalKeypair, cipher: KeypairCipher) {
        val plaintext = JSONObject()
            .put("public_key_pem", kp.publicKeyPem)
            .put("private_key_pem", kp.privateKeyPem)
            .toString()
            .toByteArray(StandardCharsets.UTF_8)
        val encrypted = cipher.encrypt(plaintext)
        val envelope = JSONObject()
            .put("version", ENCRYPTED_FORMAT_VERSION)
            .put("alg", AesGcmKeypairCipher.TRANSFORMATION)
            .put("ciphertext", Base64.getEncoder().encodeToString(encrypted))
            .toString(2)

        val tmp = File(file.parentFile, "$KEYPAIR_FILE.tmp")
        tmp.writeText(envelope, StandardCharsets.UTF_8)
        tmp.setReadable(false, false)
        tmp.setReadable(true, true)
        tmp.setWritable(false, false)
        tmp.setWritable(true, true)
        runCatching {
            Files.move(tmp.toPath(), file.toPath(), StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE)
        }.recoverCatching {
            Files.move(tmp.toPath(), file.toPath(), StandardCopyOption.REPLACE_EXISTING)
        }.getOrThrow()
    }

    fun loadConfig(context: Context): CharmConfig? {
        val candidates = listOfNotNull(
            File(context.filesDir, CONFIG_FILE),
            context.getExternalFilesDir(null)?.let { File(it, CONFIG_FILE) },
        )
        return loadConfigFromFiles(candidates)
    }

    internal fun loadConfigFromFiles(candidates: List<File>): CharmConfig? {
        for (file in candidates) {
            if (!file.exists() || !file.isFile) continue
            val parsed = runCatching { parseConfig(file.readText()) }.getOrNull()
            if (parsed != null) return parsed
        }
        return null
    }

    internal fun parseConfig(raw: String): CharmConfig? {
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
