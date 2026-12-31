package io.github.filefox.kot

import android.content.Context
import android.os.Build
import android.util.Log
import java.io.File

/**
 * Manages the bundled zero-CGO Go control daemon (`libkotctl.so`) and locates `libkot.so`.
 * Runs without root for Tier-2 (UDP/H3-Masq) & Tier-3 (XHTTP); `kotctl` optionally elevates
 * `libkot.so` via `su` only when the user enables Root Fake-TCP mode.
 */
object KotDaemonController {
    private const val TAG = "KotDaemon"
    const val API_PORT = 18082
    const val API_URL = "http://127.0.0.1:$API_PORT"

    @Volatile
    private var daemonProcess: Process? = null

    fun runtimeDir(context: Context): File = File(context.filesDir, "runtime").apply { mkdirs() }
    fun tunSocketFile(context: Context): File = File(runtimeDir(context), "tun.sock")

    @Synchronized
    fun ensureStarted(context: Context) {
        val existing = daemonProcess
        if (existing != null && existing.isAlive) {
            return
        }
        val nativeDir = File(context.applicationInfo.nativeLibraryDir)
        val kotctl = File(nativeDir, "libkotctl.so")
        val kot = File(nativeDir, "libkot.so")
        if (!kotctl.exists()) {
            Log.e(TAG, "Missing bundled daemon: ${kotctl.absolutePath}")
            return
        }
        kotctl.setExecutable(true, false)
        if (kot.exists()) kot.setExecutable(true, false)

        val dir = runtimeDir(context)
        val tunSock = tunSocketFile(context)
        if (tunSock.exists()) tunSock.delete()

        val primaryAbi = Build.SUPPORTED_ABIS.firstOrNull() ?: "arm64-v8a"
        val cmd = mutableListOf(
            kotctl.absolutePath,
            "-data-dir", dir.absolutePath,
            "-listen", "127.0.0.1:$API_PORT",
            "-tun-sock", tunSock.absolutePath,
            "-tun-mtu", "1500",
            "-app-version", BuildConfig.VERSION_NAME,
            "-android-abi", primaryAbi,
        )
        if (kot.exists()) {
            cmd.add("-kot-bin")
            cmd.add(kot.absolutePath)
        }
        try {
            val pb = ProcessBuilder(cmd)
                .directory(dir)
                .redirectErrorStream(true)
            pb.environment()["SSL_CERT_DIR"] = "/apex/com.android.conscrypt/cacerts:/system/etc/security/cacerts"
            val proc = pb.start()
            daemonProcess = proc
            // Drain stdout/stderr continuously so the 64 KB pipe buffer never fills and deadlocks kotctl.
            Thread({
                try {
                    proc.inputStream.bufferedReader().useLines { lines ->
                        lines.forEach { line -> Log.d(TAG, line) }
                    }
                } catch (_: Exception) {
                }
            }, "kotctl-log-drain").apply {
                isDaemon = true
                start()
            }
            Log.i(TAG, "Started kotctl daemon on $API_URL")
        } catch (e: Exception) {
            Log.e(TAG, "Failed to start kotctl daemon", e)
        }
    }

    @Synchronized
    fun stop() {
        runCatching { daemonProcess?.destroy() }
        daemonProcess = null
    }
}
