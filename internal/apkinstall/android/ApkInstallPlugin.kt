package dev.mygo

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.Signature
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.core.content.FileProvider
import org.json.JSONObject
import java.io.File
import java.security.MessageDigest

/**
 * Installs a downloaded Artemis APK through Android's system package installer.
 * Never installs silently: checks REQUEST_INSTALL_PACKAGES, refuses an APK
 * whose package name or signing certificate differs from this app, copies the
 * APK into cacheDir (inside MyGo's FileProvider paths), and launches ACTION_VIEW
 * with a content:// URI. Android always shows its own install confirmation.
 */
class ApkInstallPlugin : MyGoPlugin {
    override fun call(method: String, args: JSONObject, reply: PluginReply) {
        val ctx = PluginHost.context
        when (method) {
            "status" -> {
                val can = Build.VERSION.SDK_INT < Build.VERSION_CODES.O ||
                    ctx.packageManager.canRequestPackageInstalls()
                reply.success(JSONObject().put("canRequestInstalls", can))
            }
            "openInstallPermission" -> {
                try {
                    val i = Intent(
                        Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:" + ctx.packageName),
                    )
                    val a = PluginHost.activity
                    if (a != null) {
                        a.startActivity(i)
                    } else {
                        ctx.startActivity(i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
                    }
                    reply.success(JSONObject().put("opened", true))
                } catch (e: Exception) {
                    reply.failure(PluginFailure("OpenSettingsFailed", e.message ?: e.toString()))
                }
            }
            "install" -> installApk(ctx, args.optString("path", ""), reply)
            else -> reply.failure(PluginFailure("UnknownMethod", method))
        }
    }

    @Suppress("DEPRECATION")
    private fun installApk(ctx: Context, path: String, reply: PluginReply) {
        try {
            val src = File(path)
            if (!src.isFile) {
                reply.failure(PluginFailure("MissingFile", "APK file does not exist: $path"))
                return
            }
            val pm = ctx.packageManager
            val flags = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                PackageManager.GET_SIGNING_CERTIFICATES
            } else {
                PackageManager.GET_SIGNATURES
            }
            val info = pm.getPackageArchiveInfo(path, flags)
            if (info == null || info.packageName != ctx.packageName) {
                reply.failure(PluginFailure("PackageMismatch", "APK package name does not match Artemis"))
                return
            }
            val installedHashes = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                val pi = pm.getPackageInfo(ctx.packageName, flags)
                val si = pi.signingInfo
                signerHashes(if (si != null && !si.hasMultipleSigners() && si.apkContentsSigners.isEmpty()) si.signingCertificateHistory else si?.apkContentsSigners)
            } else {
                val pi = pm.getPackageInfo(ctx.packageName, flags)
                signerHashes(pi.signatures)
            }
            val archiveSigners: Array<Signature>? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                val si = info.signingInfo
                if (si != null && !si.hasMultipleSigners() && si.apkContentsSigners.isEmpty()) si.signingCertificateHistory else si?.apkContentsSigners
            } else {
                info.signatures
            }
            val archiveHashes = signerHashes(archiveSigners)
            if (installedHashes.isEmpty() || archiveHashes.isEmpty() || installedHashes != archiveHashes) {
                reply.failure(PluginFailure("SignatureMismatch", "APK signing certificate differs from installed app"))
                return
            }

            // Copy into cacheDir so MyGo's FileProvider (cache-path) serves it.
            val dir = File(ctx.cacheDir, "artemis-updates")
            dir.mkdirs()
            val dest = File(dir, "install-" + System.currentTimeMillis() + ".apk")
            src.inputStream().use { input -> dest.outputStream().use { out -> input.copyTo(out) } }
            dir.listFiles()?.forEach { f -> if (f.name != dest.name && f.name.endsWith(".apk")) f.delete() }

            val uri = FileProvider.getUriForFile(ctx, ctx.packageName + ".mygo.files", dest)
            val intent = Intent(Intent.ACTION_VIEW)
                .setDataAndType(uri, "application/vnd.android.package-archive")
                .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            val a = PluginHost.activity
            try {
                if (a != null) a.startActivity(intent) else ctx.startActivity(intent)
            } catch (e: ActivityNotFoundException) {
                dest.delete()
                reply.failure(PluginFailure("InstallerNotFound", e.message ?: e.toString()))
                return
            } catch (e: SecurityException) {
                reply.failure(PluginFailure("InstallSecurity", e.message ?: e.toString()))
                return
            }
            reply.success(JSONObject().put("launched", true))
        } catch (e: Exception) {
            reply.failure(PluginFailure("InstallFailed", e.message ?: e.toString()))
        }
    }

    private fun signerHashes(signers: Array<Signature>?): Set<String> {
        if (signers == null || signers.isEmpty()) return emptySet()
        val md = MessageDigest.getInstance("SHA-256")
        val out = HashSet<String>()
        for (sig in signers) {
            val digest = md.digest(sig.toByteArray())
            val sb = StringBuilder(digest.size * 2)
            for (b in digest) {
                sb.append(String.format("%02x", b.toInt() and 0xff))
            }
            out.add(sb.toString())
        }
        return out
    }
}
