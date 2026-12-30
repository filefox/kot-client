package io.github.filefox.kot

import android.annotation.SuppressLint
import android.content.Intent
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts

class MainActivity : TauriActivity() {
    private var pendingMtu = 1500
    private var pendingBypassLan = true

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
    }

    @SuppressLint("JavascriptInterface")
    override fun onWebViewCreate(webView: WebView) {
        super.onWebViewCreate(webView)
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
        fun getApiUrl(): String = KotDaemonController.API_URL
    }
}
