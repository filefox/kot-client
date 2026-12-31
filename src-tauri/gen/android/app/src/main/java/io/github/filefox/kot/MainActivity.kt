package io.github.filefox.kot

import android.annotation.SuppressLint
import android.content.Intent
import android.graphics.Color
import android.net.Uri
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.util.Log
import android.view.View
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.content.FileProvider
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import java.io.File

class MainActivity : TauriActivity() {
    private var pendingMtu = 1500
    private var pendingBypassLan = true
    private var pendingApkPath: String? = null
    private var rootContentView: View? = null

    private val vpnPermLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { res ->
        if (res.resultCode == RESULT_OK) {
            launchVpnService(pendingMtu, pendingBypassLan)
        }
    }

    private val installPermLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) {
        val apkPath = pendingApkPath
        if (apkPath != null && (Build.VERSION.SDK_INT < Build.VERSION_CODES.O || packageManager.canRequestPackageInstalls())) {
            pendingApkPath = null
            launchApkInstaller(apkPath)
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        KotDaemonController.ensureStarted(this)
        super.onCreate(savedInstanceState)
        val content = findViewById<View>(android.R.id.content)
        rootContentView = content
        content.setBackgroundColor(Color.parseColor("#090d16"))
        ViewCompat.setOnApplyWindowInsetsListener(content) { v, insets ->
            val bars = insets.getInsets(
                WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout()
            )
            v.setPadding(bars.left, bars.top, bars.right, bars.bottom)
            WindowInsetsCompat.CONSUMED
        }
    }

    @SuppressLint("JavascriptInterface")
    override fun onWebViewCreate(webView: WebView) {
        super.onWebViewCreate(webView)
        webView.settings.useWideViewPort = true
        webView.settings.loadWithOverviewMode = true
        webView.addJavascriptInterface(JsBridge(), "KotAndroid")
    }

    private fun launchVpnService(mtu: Int, bypassLan: Boolean) {
        val intent = Intent(this, KotVpnService::class.java).apply {
            action = KotVpnService.ACTION_START
            putExtra(KotVpnService.EXTRA_MTU, mtu)
            putExtra(KotVpnService.EXTRA_BYPASS_LAN, bypassLan)
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            startForegroundService(intent)
        } else {
            startService(intent)
        }
    }

    private fun launchApkInstaller(rawPath: String): String {
        return try {
            val updatesDir = File(KotDaemonController.runtimeDir(this), "updates").canonicalFile
            val apkFile = File(rawPath).canonicalFile
            if (!apkFile.exists() || !apkFile.isFile) {
                return "error:APK 文件不存在"
            }
            if (!apkFile.path.startsWith(updatesDir.path + File.separator)) {
                return "error:拒绝安装非更新目录的 APK"
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O && !packageManager.canRequestPackageInstalls()) {
                pendingApkPath = apkFile.absolutePath
                val permIntent = Intent(
                    Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                    Uri.parse("package:$packageName")
                )
                installPermLauncher.launch(permIntent)
                return "need_permission"
            }
            val uri = FileProvider.getUriForFile(this, "$packageName.fileprovider", apkFile)
            val intent = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(uri, "application/vnd.android.package-archive")
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            startActivity(intent)
            "ok"
        } catch (e: Exception) {
            Log.e("KotUpdater", "Failed to launch APK installer", e)
            "error:${e.message ?: "启动安装器失败"}"
        }
    }

    private inner class JsBridge {
        @JavascriptInterface
        fun setLightSystemBars(isLight: Boolean) {
            runOnUiThread {
                val bg = Color.parseColor(if (isLight) "#f4f6fa" else "#090d16")
                window.decorView.setBackgroundColor(bg)
                rootContentView?.setBackgroundColor(bg)
                val ctrl = WindowCompat.getInsetsController(window, window.decorView)
                ctrl.isAppearanceLightStatusBars = isLight
                ctrl.isAppearanceLightNavigationBars = isLight
            }
        }

        @JavascriptInterface
        fun startVpn(mtu: Int, bypassLan: Boolean) {
            runOnUiThread {
                pendingMtu = mtu
                pendingBypassLan = bypassLan
                val prep = VpnService.prepare(this@MainActivity)
                if (prep != null) {
                    vpnPermLauncher.launch(prep)
                } else {
                    launchVpnService(mtu, bypassLan)
                }
            }
        }

        @JavascriptInterface
        fun stopVpn() {
            val intent = Intent(this@MainActivity, KotVpnService::class.java).apply {
                action = KotVpnService.ACTION_STOP
            }
            startService(intent)
        }

        @JavascriptInterface
        fun isVpnRunning(): Boolean = KotVpnService.isRunning

        @JavascriptInterface
        fun updateVpnSpeed(text: String) {
            KotVpnService.updateSpeedNotification(text)
        }

        @JavascriptInterface
        fun getApiUrl(): String = KotDaemonController.API_URL

        @JavascriptInterface
        fun getAppVersion(): String = BuildConfig.VERSION_NAME

        @JavascriptInterface
        fun installApk(path: String): String {
            var result = "ok"
            val latch = java.util.concurrent.CountDownLatch(1)
            runOnUiThread {
                result = launchApkInstaller(path)
                latch.countDown()
            }
            latch.await()
            return result
        }

        @JavascriptInterface
        fun openUrl(url: String) {
            val trimmed = url.trim()
            if (!trimmed.startsWith("https://") && !trimmed.startsWith("http://")) return
            runOnUiThread {
                runCatching {
                    startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(trimmed)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
                }
            }
        }
    }
}
