package dev.mygo

import android.os.Build
import android.provider.Settings
import org.json.JSONObject
import java.util.concurrent.TimeUnit

/**
 * Reports the phone's marketing model, Android version, and user-visible device
 * name. All fields are display-only and need no runtime permissions. Read once
 * and cached by the Go bridge; calls arrive on the plugin's UI thread.
 */
class DeviceFactsPlugin : MyGoPlugin {
    override fun call(method: String, args: JSONObject, reply: PluginReply) {
        when (method) {
            "facts" -> reply.success(
                JSONObject()
                    .put("model", deviceModel())
                    .put("osVersion", (Build.VERSION.RELEASE ?: "").trim())
                    .put("deviceName", deviceName()),
            )
            else -> reply.failure(PluginFailure("UnknownMethod", method))
        }
    }

    private fun deviceModel(): String {
        // Xiaomi HyperOS's official recommendation is ro.product.marketname
        // before ro.product.model (Build.MODEL): new Xiaomi devices put a
        // certification code like 2512BPNDAC in ro.product.model.
        val marketingKeys = listOf(
            "ro.product.marketname",
            "ro.vendor.oplus.market.name",
            "ro.config.marketing_name",
        )
        for (key in marketingKeys) {
            val value = systemProperty(key)
            if (value.isNotEmpty()) return value
        }
        return (Build.MODEL ?: "").trim()
    }

    private fun systemProperty(key: String): String {
        try {
            val clazz = Class.forName("android.os.SystemProperties")
            val get = clazz.getDeclaredMethod("get", String::class.java, String::class.java)
            val value = get.invoke(null, key, "") as? String
            if (!value.isNullOrBlank()) return value.trim()
        } catch (_: Throwable) {
            // Fall through to the getprop executable if hidden-API rules block reflection.
        }
        var process: Process? = null
        return try {
            process = ProcessBuilder("/system/bin/getprop", key).redirectErrorStream(true).start()
            val output = process.inputStream.bufferedReader(Charsets.UTF_8).readText().trim()
            process.waitFor(1, TimeUnit.SECONDS)
            output
        } catch (_: Throwable) {
            ""
        } finally {
            process?.destroy()
        }
    }

    private fun deviceName(): String {
        val cr = PluginHost.context.contentResolver
        val global = try {
            Settings.Global.getString(cr, Settings.Global.DEVICE_NAME)
        } catch (_: Throwable) {
            null
        }
        if (!global.isNullOrBlank()) return global.trim()
        // Settings.Secure's bluetooth_name is restricted to targetSdk <= 31;
        // Settings.Global.DEVICE_NAME above is the modern no-permission path.
        if (Build.VERSION.SDK_INT <= 31) {
            val secure = try {
                @Suppress("DEPRECATION")
                Settings.Secure.getString(cr, "bluetooth_name")
            } catch (_: Throwable) {
                null
            }
            if (!secure.isNullOrBlank()) return secure.trim()
        }
        return ""
    }
}
