use serde::Serialize;

#[cfg(desktop)]
mod tray;

#[cfg(desktop)]
use std::path::PathBuf;
#[cfg(desktop)]
use std::process::{Child, Command};
#[cfg(desktop)]
use std::sync::Mutex;

#[derive(Serialize)]
struct RuntimeInfo {
    api_url: String,
    api_token: String,
    platform: String,
}

#[cfg(desktop)]
struct DaemonState {
    child: Mutex<Option<Child>>,
}

#[cfg(desktop)]
fn find_desktop_bin(app: &tauri::AppHandle, name: &str) -> Option<PathBuf> {
    use tauri::Manager;
    let exe_name = if cfg!(windows) {
        format!("{name}.exe")
    } else {
        name.to_string()
    };

    let mut candidates = Vec::new();
    if let Ok(res_dir) = app.path().resource_dir() {
        candidates.push(res_dir.join(&exe_name));
        candidates.push(res_dir.join("binaries").join(&exe_name));
    }
    if let Ok(cur_exe) = std::env::current_exe() {
        if let Some(dir) = cur_exe.parent() {
            candidates.push(dir.join(&exe_name));
            candidates.push(dir.join("bin").join(&exe_name));
            candidates.push(dir.join("binaries").join(&exe_name));
        }
    }
    candidates.into_iter().find(|p| p.is_file())
}

#[cfg(desktop)]
fn spawn_kotctl(app: &tauri::AppHandle, api_listen: &str) -> Option<Child> {
    let kotctl = find_desktop_bin(app, "kotctl")?;
    let mut cmd = Command::new(&kotctl);
    cmd.args([
        "-listen",
        api_listen,
        "-app-version",
        env!("CARGO_PKG_VERSION"),
        "-app-pid",
        &std::process::id().to_string(),
    ]);
    if let Ok(cur_exe) = std::env::current_exe() {
        cmd.args(["-app-bin", &cur_exe.to_string_lossy()]);
    }
    if let Some(kot) = find_desktop_bin(app, "kot") {
        cmd.args(["-kot-bin", &kot.to_string_lossy()]);
    }
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        const CREATE_NO_WINDOW: u32 = 0x08000000;
        cmd.creation_flags(CREATE_NO_WINDOW);
    }
    cmd.spawn().ok()
}

#[tauri::command]
fn get_runtime_info() -> RuntimeInfo {
    let platform = if cfg!(target_os = "android") {
        "android"
    } else if cfg!(target_os = "windows") {
        "windows"
    } else if cfg!(target_os = "macos") {
        "macos"
    } else {
        "linux"
    };
    RuntimeInfo {
        api_url: "http://127.0.0.1:18082".to_string(),
        api_token: String::new(),
        platform: platform.to_string(),
    }
}

#[tauri::command]
fn android_vpn_start(_mtu: Option<u32>, _bypass_lan: Option<bool>) -> Result<(), String> {
    // On Android, KotVpnService is controlled via the Kotlin bridge (window.KotAndroid)
    // injected in MainActivity.kt, or falls back cleanly in proxy-only mode.
    Ok(())
}

#[tauri::command]
fn android_vpn_stop() -> Result<(), String> {
    Ok(())
}

#[tauri::command]
fn update_tray_speed(_app: tauri::AppHandle, _rx_bps: f64, _tx_bps: f64, _running: bool) {
    #[cfg(desktop)]
    tray::update_speed(&_app, _rx_bps, _tx_bps, _running);
}

#[cfg(desktop)]
fn terminate_child(child: &mut Child) {
    #[cfg(unix)]
    {
        let pid = child.id().to_string();
        let _ = Command::new("kill").args(["-TERM", &pid]).status();
        for _ in 0..25 {
            if let Ok(Some(_)) = child.try_wait() {
                return;
            }
            std::thread::sleep(std::time::Duration::from_millis(100));
        }
    }
    let _ = child.kill();
    let _ = child.wait();
}

#[tauri::command]
fn exit_app(app: tauri::AppHandle) {
    #[cfg(desktop)]
    {
        use tauri::Manager;
        if let Some(state) = app.try_state::<DaemonState>() {
            if let Ok(mut guard) = state.child.lock() {
                if let Some(mut child) = guard.take() {
                    terminate_child(&mut child);
                }
            }
        }
    }
    app.exit(0);
}

#[tauri::command]
fn open_external_url(url: String) -> Result<(), String> {
    let trimmed = url.trim();
    if !trimmed.starts_with("https://") && !trimmed.starts_with("http://") {
        return Err("unsupported URL scheme".to_string());
    }
    #[cfg(target_os = "windows")]
    {
        use std::os::windows::process::CommandExt;
        Command::new("cmd")
            .args(["/C", "start", "", trimmed])
            .creation_flags(0x08000000)
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    #[cfg(target_os = "macos")]
    {
        Command::new("open")
            .arg(trimmed)
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    #[cfg(all(unix, not(target_os = "macos"), not(target_os = "android")))]
    {
        Command::new("xdg-open")
            .arg(trimmed)
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    Ok(())
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    let builder = tauri::Builder::default()
        .invoke_handler(tauri::generate_handler![
            get_runtime_info,
            android_vpn_start,
            android_vpn_stop,
            update_tray_speed,
            exit_app,
            open_external_url
        ]);

    #[cfg(desktop)]
    let builder = builder
        .setup(|app| {
            use tauri::Manager;
            let listen = "127.0.0.1:18082";
            let child = spawn_kotctl(app.handle(), listen);
            app.manage(DaemonState {
                child: Mutex::new(child),
            });
            app.manage(tray::TrayState::default());
            let _ = tray::setup_tray(app.handle());
            #[cfg(target_os = "macos")]
            {
                use tauri::menu::{Menu, PredefinedMenuItem, Submenu};
                if let (Ok(app_menu), Ok(edit_menu), Ok(win_menu)) = (
                    Submenu::with_items(
                        app,
                        "kot",
                        true,
                        &[
                            &PredefinedMenuItem::about(app, None, None)?,
                            &PredefinedMenuItem::separator(app)?,
                            &PredefinedMenuItem::hide(app, None)?,
                            &PredefinedMenuItem::hide_others(app, None)?,
                            &PredefinedMenuItem::show_all(app, None)?,
                            &PredefinedMenuItem::separator(app)?,
                            &PredefinedMenuItem::quit(app, None)?,
                        ],
                    ),
                    Submenu::with_items(
                        app,
                        "Edit",
                        true,
                        &[
                            &PredefinedMenuItem::undo(app, None)?,
                            &PredefinedMenuItem::redo(app, None)?,
                            &PredefinedMenuItem::separator(app)?,
                            &PredefinedMenuItem::cut(app, None)?,
                            &PredefinedMenuItem::copy(app, None)?,
                            &PredefinedMenuItem::paste(app, None)?,
                            &PredefinedMenuItem::select_all(app, None)?,
                        ],
                    ),
                    Submenu::with_items(
                        app,
                        "Window",
                        true,
                        &[
                            &PredefinedMenuItem::minimize(app, None)?,
                            &PredefinedMenuItem::close_window(app, None)?,
                        ],
                    ),
                ) {
                    if let Ok(menu) = Menu::with_items(app, &[&app_menu, &edit_menu, &win_menu]) {
                        let _ = app.set_menu(menu);
                    }
                }
            }
            Ok(())
        })
        .on_window_event(|window, event| {
            if let tauri::WindowEvent::CloseRequested { api, .. } = event {
                let _ = window.hide();
                api.prevent_close();
            }
        });

    let app = builder
        .build(tauri::generate_context!())
        .expect("error while building kot-client");

    app.run(|_app_handle, event| {
        #[cfg(target_os = "macos")]
        if let tauri::RunEvent::Reopen {
            has_visible_windows: false,
            ..
        } = &event
        {
            use tauri::Manager;
            if let Some(w) = _app_handle.get_webview_window("main") {
                let _ = w.show();
                let _ = w.set_focus();
            }
        }
        #[cfg(desktop)]
        if let tauri::RunEvent::Exit = event {
            use tauri::Manager;
            if let Some(state) = _app_handle.try_state::<DaemonState>() {
                if let Ok(mut guard) = state.child.lock() {
                    if let Some(mut child) = guard.take() {
                        terminate_child(&mut child);
                    }
                }
            }
        }
        let _ = event;
    });
}
