# Preserve Tauri v2 and KotAndroid JavascriptInterface bridge in release builds
-keepattributes JavascriptInterface
-keepclassmembers class * {
    @android.webkit.JavascriptInterface <methods>;
}
-keep class io.github.filefox.kot.** { *; }
-keep class app.tauri.** { *; }
