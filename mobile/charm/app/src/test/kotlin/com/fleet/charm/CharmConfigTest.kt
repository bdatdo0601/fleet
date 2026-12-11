package com.fleet.charm

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey

class CharmConfigTest {
    @get:Rule
    val tmpDir = TemporaryFolder()

    private fun testCipher(key: SecretKey = generateAesKey()): AesGcmKeypairCipher {
        return AesGcmKeypairCipher { key }
    }

    private fun generateAesKey(): SecretKey {
        return KeyGenerator.getInstance("AES").apply { init(256) }.generateKey()
    }

    @Test
    fun aesGcmCipherRoundtripAndTamperDetection() {
        val cipher = testCipher()
        val plaintext = """{"private_key_pem":"secret-key-material"}""".toByteArray(Charsets.UTF_8)

        val encrypted1 = cipher.encrypt(plaintext)
        val encrypted2 = cipher.encrypt(plaintext)
        assertFalse("IV must randomize ciphertext", encrypted1.contentEquals(encrypted2))
        assertEquals(String(plaintext, Charsets.UTF_8), String(cipher.decrypt(encrypted1), Charsets.UTF_8))

        val tampered = encrypted1.copyOf()
        tampered[tampered.lastIndex] = (tampered.lastIndex.let { tampered[it].toInt() xor 0xFF }).toByte()
        var failed = false
        try {
            cipher.decrypt(tampered)
        } catch (_: Exception) {
            failed = true
        }
        assertTrue("tampered GCM payload must throw", failed)
    }

    @Test
    fun ensureKeypairEncryptsOnDiskAndReloadsSameKeys() {
        val dir = tmpDir.newFolder("files")
        val cipher = testCipher()
        var genCount = 0
        val generator = {
            genCount++
            LocalKeypair(
                publicKeyPem = "-----BEGIN NEBULA X25519 PUBLIC KEY-----\npub-$genCount\n-----END NEBULA X25519 PUBLIC KEY-----",
                privateKeyPem = "-----BEGIN NEBULA X25519 PRIVATE KEY-----\npriv-secret-$genCount\n-----END NEBULA X25519 PRIVATE KEY-----",
            )
        }

        val first = CharmConfigStore.ensureKeypairInDir(
            filesDir = dir,
            cipher = cipher,
            generator = generator,
            logPublicKeyFn = {},
            logWarningFn = { _, _ -> },
        )
        assertEquals(1, genCount)

        val onDisk = File(dir, "keypair.json").readText()
        assertFalse("private key must not be plaintext on disk", onDisk.contains("priv-secret-1"))
        assertFalse("private_key_pem field must not be plaintext on disk", onDisk.contains("private_key_pem"))
        val envelope = JSONObject(onDisk)
        assertEquals(1, envelope.getInt("version"))
        assertTrue(envelope.getString("ciphertext").isNotBlank())

        val second = CharmConfigStore.ensureKeypairInDir(
            filesDir = dir,
            cipher = cipher,
            generator = generator,
            logPublicKeyFn = {},
            logWarningFn = { _, _ -> },
        )
        assertEquals(1, genCount)
        assertEquals(first, second)
    }

    @Test
    fun ensureKeypairMigratesLegacyPlaintextToEncryptedFormat() {
        val dir = tmpDir.newFolder("legacy")
        val legacyPub = "-----BEGIN NEBULA X25519 PUBLIC KEY-----\nlegacy-pub\n-----END NEBULA X25519 PUBLIC KEY-----"
        val legacyPriv = "-----BEGIN NEBULA X25519 PRIVATE KEY-----\nlegacy-priv\n-----END NEBULA X25519 PRIVATE KEY-----"
        File(dir, "keypair.json").writeText(
            JSONObject()
                .put("public_key_pem", legacyPub)
                .put("private_key_pem", legacyPriv)
                .toString(2),
        )

        val cipher = testCipher()
        var regenerated = false
        val loaded = CharmConfigStore.ensureKeypairInDir(
            filesDir = dir,
            cipher = cipher,
            generator = {
                regenerated = true
                LocalKeypair("new-pub", "new-priv")
            },
            logPublicKeyFn = {},
            logWarningFn = { _, _ -> },
        )
        assertFalse("legacy plaintext keypair should migrate without regenerating", regenerated)
        assertEquals(legacyPub, loaded.publicKeyPem)
        assertEquals(legacyPriv, loaded.privateKeyPem)

        val migratedDisk = File(dir, "keypair.json").readText()
        assertFalse("migrated keypair.json must no longer contain plaintext private key", migratedDisk.contains("legacy-priv"))
        assertTrue(JSONObject(migratedDisk).has("ciphertext"))
    }

    @Test
    fun ensureKeypairRotatesWhenCipherKeyCannotDecrypt() {
        val dir = tmpDir.newFolder("rotate")
        val oldCipher = testCipher(generateAesKey())
        val newCipher = testCipher(generateAesKey())

        var seq = 0
        val generator = {
            seq++
            LocalKeypair("pub-$seq", "priv-$seq")
        }

        val first = CharmConfigStore.ensureKeypairInDir(dir, oldCipher, generator, {}, { _, _ -> })
        var warned = false
        val rotated = CharmConfigStore.ensureKeypairInDir(dir, newCipher, generator, {}) { _, _ -> warned = true }

        assertTrue(warned)
        assertNotEquals(first.privateKeyPem, rotated.privateKeyPem)
        assertEquals("priv-2", rotated.privateKeyPem)
    }

    @Test
    fun parseConfigAndResolveNebulaYaml() {
        assertNull(CharmConfigStore.parseConfig("""{"base_url":"","nebula_config_yaml":"tun:\n  mtu: 1300"}"""))
        assertNull(CharmConfigStore.parseConfig("""{"base_url":"https://fleet.test","nebula_config_yaml":""}"""))

        val parsed = CharmConfigStore.parseConfig(
            """
            {
              "device_name": "",
              "base_url": "https://fleet.test///",
              "channel": "  ",
              "tls_ca_pem": " CA ",
              "nebula_config_yaml": "pki:\n  key: __PRIVATE_KEY__\ntun:\n  mtu: 1300"
            }
            """.trimIndent(),
        )
        assertNotNull(parsed)
        assertEquals("pw3-charm", parsed!!.deviceName)
        assertEquals("https://fleet.test", parsed.baseUrl)
        assertEquals("general", parsed.channel)
        assertEquals("CA", parsed.tlsCaPem)

        val resolved = parsed.resolveNebulaYaml("LINE1\nLINE2")
        assertEquals("pki:\n  key: |\n    LINE1\n    LINE2\ntun:\n  mtu: 1300", resolved)

        val direct = parsed.copy(nebulaConfigYaml = "pki:\n  key: inline").resolveNebulaYaml("IGNORED")
        assertEquals("pki:\n  key: inline", direct)
    }

    @Test
    fun loadConfigFromFilesPrefersFirstValidCandidate() {
        val dir = tmpDir.newFolder("cfg")
        val invalid = File(dir, "invalid.json").apply { writeText("{bad json") }
        val primary = File(dir, "primary.json").apply {
            writeText("""{"device_name":"primary-watch","base_url":"https://a.test","nebula_config_yaml":"tun:\n  mtu: 1300"}""")
        }
        val fallback = File(dir, "fallback.json").apply {
            writeText("""{"device_name":"fallback-watch","base_url":"https://b.test","nebula_config_yaml":"tun:\n  mtu: 1300"}""")
        }

        val loaded = CharmConfigStore.loadConfigFromFiles(listOf(File(dir, "missing.json"), invalid, primary, fallback))
        assertNotNull(loaded)
        assertEquals("primary-watch", loaded!!.deviceName)
        assertEquals("https://a.test", loaded.baseUrl)
    }
}
