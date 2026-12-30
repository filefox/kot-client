package io.github.filefox.kot

import android.annotation.SuppressLint
import android.graphics.Color
import android.content.Intent
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.view.View
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat

class MainActivity : TauriActivity() {
    private var pendingMtu = 1500
    private var pendingBypassLan = true
    private var rootContentView: View? = null

    private val vpnPermLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { res ->
        if (res.resultCode == RESULT_OK) {
            launchVpnService(pendingMtu, pendingBypassLan)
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
    }
}
