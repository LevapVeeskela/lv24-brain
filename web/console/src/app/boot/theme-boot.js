// Classic, synchronous, same-origin script in <head> (vite.config.ts emits it as a
// hashed asset): sets <html data-theme> from the stored choice before the first
// paint, as PreferencesStore does after it (theme-boot.test.ts pins both).
// No module and no imports, so it runs before the stylesheet paints.
(function () {
  var theme = "system";
  try {
    var stored = window.localStorage.getItem("lv24-brain-console.theme");
    if (stored === "system" || stored === "dark" || stored === "light") theme = stored;
  } catch (error) {
    // Blocked storage: the system theme, as the store falls back to.
  }
  document.documentElement.setAttribute("data-theme", theme);
})();
