package io.github.filefox.kot

import android.content.Intent
import android.net.VpnService
import android.os.Build
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService

class KotTileService : TileService() {
    override fun onStartListening() {
        super.onStartListening()
        qsTile?.apply {
            state = if (KotVpnService.isRunning) Tile.STATE_ACTIVE else Tile.STATE_INACTIVE
            updateTile()
        }
    }

    override fun onClick() {
        super.onClick()
        if (KotVpnService.isRunning) {
            startService(Intent(this, KotVpnService::class.java).apply { action = KotVpnService.ACTION_STOP })
            qsTile?.apply { state = Tile.STATE_INACTIVE; updateTile() }
        } else if (VpnService.prepare(this) == null) {
            val intent = Intent(this, KotVpnService::class.java).apply { action = KotVpnService.ACTION_START }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) startForegroundService(intent) else startService(intent)
            qsTile?.apply { state = Tile.STATE_ACTIVE; updateTile() }
        } else {
            startActivity(Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        }
    }
}
