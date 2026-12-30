package io.github.filefox.kot

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.IpPrefix
import android.net.LocalSocket
import android.net.LocalSocketAddress
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import android.util.Log
import androidx.core.app.NotificationCompat
import java.net.HttpURLConnection
import java.net.InetAddress
import java.net.URL
import java.util.concurrent.atomic.AtomicLong

/**
 * Zero-root Android VpnService that captures device IP traffic into a TUN interface,
 * excludes this app's own package to prevent routing loops (both zero-root UDP/XHTTP
 * and Root Fake-TCP), and passes the TUN fd over Unix socket SCM_RIGHTS to `kotctl`.
 */
class KotVpnService : VpnService() {
    companion object {
        const val TAG = "KotVpnService"
        const val ACTION_START = "io.github.filefox.kot.VPN_START"
        const val ACTION_STOP = "io.github.filefox.kot.VPN_STOP"
        const val EXTRA_MTU = "mtu"
        const val EXTRA_BYPASS_LAN = "bypass_lan"
        private const val CHANNEL_ID = "kot_vpn_channel"
        private const val NOTIF_ID = 1001

        @Volatile
        var isRunning: Boolean = false
            private set

        @Volatile
        private var activeInstance: KotVpnService? = null

        @Volatile
        private var lastNotifText: String = ""

        fun updateSpeedNotification(text: String) {
            val svc = activeInstance ?: return
            if (!isRunning || text.isBlank() || text == lastNotifText) return
            lastNotifText = text
            runCatching {
                val mgr = svc.getSystemService(NotificationManager::class.java)
                mgr?.notify(NOTIF_ID, svc.buildNotification(text))
            }
        }
    }

    private var tunPfd: ParcelFileDescriptor? = null
    private val vpnLock = Any()
    private val vpnGen = AtomicLong(0)

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        ensureChannel()
        if (intent?.action == ACTION_STOP) {
            val stopGen = vpnGen.incrementAndGet()
            stopVpn(stopGen)
            stopSelf()
            return START_NOT_STICKY
        }
        val startGen = vpnGen.incrementAndGet()
        val mtu = intent?.getIntExtra(EXTRA_MTU, 1500) ?: 1500
        val bypassLan = intent?.getBooleanExtra(EXTRA_BYPASS_LAN, true) ?: true
        activeInstance = this
        lastNotifText = ""
        startForegroundCompat(buildNotification("kot VPN 启动中..."))
        Thread({
            startVpn(startGen, mtu.coerceIn(1280, 9000), bypassLan)
        }, "kot-vpn-start").apply {
            isDaemon = true
            start()
        }
        return START_STICKY
    }

    private fun startVpn(gen: Long, mtu: Int, bypassLan: Boolean) = synchronized(vpnLock) {
        if (vpnGen.get() != gen) {
            Log.i(TAG, "startVpn($gen) superseded by gen=${vpnGen.get()}, skipping")
            return@synchronized
        }
        val t0 = System.currentTimeMillis()
        KotDaemonController.ensureStarted(this)
        try {
            val builder = Builder()
                .setSession("kot")
                .setMtu(mtu)
                .addAddress("198.18.0.1", 30)
                // Use real reachable DNS servers routed through TUN -> kot (198.18.0.2 has no listener and black-holes DNS).
                .addDnsServer("223.5.5.5")
                .addDnsServer("8.8.8.8")
                .addDisallowedApplication(packageName)

            if (bypassLan) {
                // Route non-private IPv4 space into the TUN (simple safe default).
                addBypassLanRoutes(builder)
            } else {
                builder.addRoute("0.0.0.0", 0)
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    runCatching { builder.excludeRoute(IpPrefix(InetAddress.getByName("127.0.0.0"), 8)) }
                }
            }

            val pfd = builder.establish() ?: run {
                Log.e(TAG, "VpnService.Builder.establish() returned null")
                stopSelf()
                return@synchronized
            }
            if (vpnGen.get() != gen) {
                runCatching { pfd.close() }
                return@synchronized
            }
            tunPfd?.close()
            tunPfd = pfd

            val sockPath = KotDaemonController.tunSocketFile(this).absolutePath
            var ok = false
            repeat(20) {
                if (vpnGen.get() != gen) return@repeat
                if (!ok && sendTunFd(sockPath, pfd)) {
                    ok = true
                } else if (!ok) {
                    Thread.sleep(150)
                }
            }
            if (vpnGen.get() != gen) {
                runCatching { pfd.close() }
                if (tunPfd === pfd) tunPfd = null
                return@synchronized
            }
            isRunning = ok
            val elapsed = System.currentTimeMillis() - t0
            if (!ok) {
                Log.e(TAG, "Failed to hand off TUN fd to kotctl at $sockPath after ${elapsed}ms")
                stopVpn(gen)
                stopSelf()
            } else {
                Log.i(TAG, "VPN TUN bridge active in ${elapsed}ms (mtu=$mtu, bypassLan=$bypassLan, gen=$gen)")
                runCatching {
                    val mgr = getSystemService(NotificationManager::class.java)
                    mgr?.notify(NOTIF_ID, buildNotification("kot VPN 已连接"))
                }
            }
        } catch (e: Exception) {
            Log.e(TAG, "Failed to establish VPN", e)
            stopVpn(gen)
            stopSelf()
        }
    }

    private fun addBypassLanRoutes(builder: Builder) {
        // Exact complement of 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8,
        // 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, and 224.0.0.0/3.
        val routes = listOf(
            "1.0.0.0" to 8, "2.0.0.0" to 7, "4.0.0.0" to 6, "8.0.0.0" to 7,
            "11.0.0.0" to 8, "12.0.0.0" to 6, "16.0.0.0" to 4, "32.0.0.0" to 3,
            "64.0.0.0" to 3, "96.0.0.0" to 6, "100.0.0.0" to 10, "100.128.0.0" to 9,
            "101.0.0.0" to 8, "102.0.0.0" to 7, "104.0.0.0" to 5, "112.0.0.0" to 5,
            "120.0.0.0" to 6, "124.0.0.0" to 7, "126.0.0.0" to 8, "128.0.0.0" to 3,
            "160.0.0.0" to 5, "168.0.0.0" to 8, "169.0.0.0" to 9, "169.128.0.0" to 10,
            "169.192.0.0" to 11, "169.224.0.0" to 12, "169.240.0.0" to 13, "169.248.0.0" to 14,
            "169.252.0.0" to 15, "169.255.0.0" to 16, "170.0.0.0" to 7, "172.0.0.0" to 12,
            "172.32.0.0" to 11, "172.64.0.0" to 10, "172.128.0.0" to 9, "173.0.0.0" to 8,
            "174.0.0.0" to 7, "176.0.0.0" to 4, "192.0.0.0" to 9, "192.128.0.0" to 11,
            "192.160.0.0" to 13, "192.169.0.0" to 16, "192.170.0.0" to 15, "192.172.0.0" to 14,
            "192.176.0.0" to 12, "192.192.0.0" to 10, "193.0.0.0" to 8, "194.0.0.0" to 7,
            "196.0.0.0" to 6, "200.0.0.0" to 5, "208.0.0.0" to 4,
        )
        for ((addr, prefix) in routes) {
            runCatching { builder.addRoute(InetAddress.getByName(addr), prefix) }
        }
    }

    private fun sendTunFd(sockPath: String, pfd: ParcelFileDescriptor): Boolean {
        return try {
            LocalSocket().use { sock ->
                sock.connect(LocalSocketAddress(sockPath, LocalSocketAddress.Namespace.FILESYSTEM))
                sock.setFileDescriptorsForSend(arrayOf(pfd.fileDescriptor))
                sock.outputStream.write(byteArrayOf(1))
                sock.outputStream.flush()
                val ack = sock.inputStream.read()
                ack == 1
            }
        } catch (e: Exception) {
            Log.w(TAG, "sendTunFd retry: ${e.message}")
            false
        }
    }

    private fun stopVpn(gen: Long = vpnGen.get()) {
        isRunning = false
        activeInstance = null
        lastNotifText = ""
        val pfdToClose = tunPfd
        tunPfd = null
        // Serialize detach with startVpn and skip detach if a newer startVpn has superseded us.
        Thread({
            synchronized(vpnLock) {
                if (vpnGen.get() == gen) {
                    runCatching {
                        val conn = (URL("${KotDaemonController.API_URL}/api/tun/detach").openConnection() as HttpURLConnection).apply {
                            requestMethod = "POST"
                            connectTimeout = 500
                            readTimeout = 500
                        }
                        conn.responseCode
                        conn.disconnect()
                    }
                } else {
                    Log.i(TAG, "stopVpn($gen) skipped remote detach (superseded by gen=${vpnGen.get()})")
                }
                runCatching { pfdToClose?.close() }
            }
        }, "kot-vpn-detach").apply {
            isDaemon = true
            start()
        }
        stopForeground(STOP_FOREGROUND_REMOVE)
    }

    override fun onDestroy() {
        stopVpn()
        super.onDestroy()
    }

    override fun onRevoke() {
        stopVpn()
        super.onRevoke()
    }

    private fun ensureChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val mgr = getSystemService(NotificationManager::class.java)
            mgr?.createNotificationChannel(
                NotificationChannel(CHANNEL_ID, "kot VPN", NotificationManager.IMPORTANCE_LOW)
            )
        }
    }

    private fun buildNotification(text: String): Notification {
        val pi = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.mipmap.ic_launcher)
            .setContentTitle("kot")
            .setContentText(text)
            .setContentIntent(pi)
            .setOngoing(true)
            .build()
    }

    private fun startForegroundCompat(notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startForeground(NOTIF_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(NOTIF_ID, notification)
        }
    }
}
