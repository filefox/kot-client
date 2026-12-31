use std::sync::Mutex;
use tauri::{
    menu::{Menu, MenuItem, PredefinedMenuItem},
    tray::{MouseButton, MouseButtonState, TrayIcon, TrayIconBuilder, TrayIconEvent},
    AppHandle, Manager,
};

pub struct TrayState {
    pub tray: Mutex<Option<TrayIcon>>,
    pub speed_item: Mutex<Option<MenuItem<tauri::Wry>>>,
    pub last_label: Mutex<String>,
}

impl Default for TrayState {
    fn default() -> Self {
        Self {
            tray: Mutex::new(None),
            speed_item: Mutex::new(None),
            last_label: Mutex::new(String::new()),
        }
    }
}

fn format_compact_bps(bps: f64) -> String {
    let v = if bps.is_finite() && bps > 0.0 {
        bps
    } else {
        0.0
    };
    if v < 1024.0 {
        format!("{:.0}B", v)
    } else if v < 1024.0 * 1024.0 {
        format!("{:.0}K", v / 1024.0)
    } else if v < 1024.0 * 1024.0 * 1024.0 {
        format!("{:.1}M", v / (1024.0 * 1024.0))
    } else {
        format!("{:.2}G", v / (1024.0 * 1024.0 * 1024.0))
    }
}

fn format_full_bps(bps: f64) -> String {
    let v = if bps.is_finite() && bps > 0.0 {
        bps
    } else {
        0.0
    };
    if v < 1024.0 {
        format!("{:.0} B/s", v)
    } else if v < 1024.0 * 1024.0 {
        format!("{:.1} KB/s", v / 1024.0)
    } else if v < 1024.0 * 1024.0 * 1024.0 {
        format!("{:.2} MB/s", v / (1024.0 * 1024.0))
    } else {
        format!("{:.2} GB/s", v / (1024.0 * 1024.0 * 1024.0))
    }
}

pub fn update_speed(app: &AppHandle, rx_bps: f64, tx_bps: f64, running: bool) {
    let Some(state) = app.try_state::<TrayState>() else {
        return;
    };
    let (compact, full, tooltip) = if running {
        let c = format!(
            "↓{} ↑{}",
            format_compact_bps(rx_bps),
            format_compact_bps(tx_bps)
        );
        let f = format!(
            "↓ {}  ·  ↑ {}",
            format_full_bps(rx_bps),
            format_full_bps(tx_bps)
        );
        let t = format!("kot · {}", f);
        (c, f, t)
    } else {
        (
            "".to_string(),
            "已停止 · 待机".to_string(),
            "kot v3.0 · 已停止".to_string(),
        )
    };

    if let Ok(mut last) = state.last_label.lock() {
        if *last == tooltip {
            return;
        }
        *last = tooltip.clone();
    }
    if let Ok(item_guard) = state.speed_item.lock() {
        if let Some(item) = item_guard.as_ref() {
            let _ = item.set_text(&full);
        }
    }
    if let Ok(tray_guard) = state.tray.lock() {
        if let Some(tray) = tray_guard.as_ref() {
            let _ = tray.set_tooltip(Some(&tooltip));
            #[cfg(target_os = "macos")]
            {
                let title = if running { Some(compact.as_str()) } else { None };
                let _ = tray.set_title(title);
            }
            #[cfg(not(target_os = "macos"))]
            {
                let _ = compact;
            }
        }
    };
}

pub fn setup_tray(app: &AppHandle) -> tauri::Result<()> {
    let speed_item = MenuItem::with_id(app, "speed", "已停止 · 待机", false, None::<&str>)?;
    let sep = PredefinedMenuItem::separator(app)?;
    let show = MenuItem::with_id(app, "show", "打开 kot", true, None::<&str>)?;
    let check_upd = MenuItem::with_id(app, "check_update", "检查更新", true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;
    let menu = Menu::with_items(app, &[&speed_item, &sep, &show, &check_upd, &quit])?;

    let mut builder = TrayIconBuilder::new()
        .menu(&menu)
        .tooltip("kot v3.0 · 已停止")
        .on_menu_event(|app, event| match event.id.as_ref() {
            "show" => {
                if let Some(w) = app.get_webview_window("main") {
                    let _ = w.show();
                    let _ = w.set_focus();
                }
            }
            "check_update" => {
                if let Some(w) = app.get_webview_window("main") {
                    let _ = w.show();
                    let _ = w.set_focus();
                    let _ = w.eval("window.__kotCheckUpdateFromTray && window.__kotCheckUpdateFromTray()");
                }
            }
            "quit" => {
                app.exit(0);
            }
            _ => {}
        })
        .on_tray_icon_event(|tray, event| {
            #[cfg(not(target_os = "macos"))]
            if let TrayIconEvent::Click {
                button: MouseButton::Left,
                button_state: MouseButtonState::Up,
                ..
            } = event
            {
                let app = tray.app_handle();
                if let Some(w) = app.get_webview_window("main") {
                    let _ = w.show();
                    let _ = w.set_focus();
                }
            }
            #[cfg(target_os = "macos")]
            {
                let _ = (tray, event);
            }
        });

    if let Some(icon) = app.default_window_icon() {
        builder = builder.icon(icon.clone());
    }
    let tray = builder.build(app)?;
    if let Some(state) = app.try_state::<TrayState>() {
        if let Ok(mut g) = state.tray.lock() {
            *g = Some(tray);
        }
        if let Ok(mut g) = state.speed_item.lock() {
            *g = Some(speed_item);
        }
    }
    Ok(())
}
