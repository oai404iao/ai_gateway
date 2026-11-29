(function () {
  try {
    var theme = localStorage.getItem("console-theme") || "system";
    var isDark =
      theme === "dark" ||
      (theme === "system" &&
        window.matchMedia &&
        window.matchMedia("(prefers-color-scheme: dark)").matches);
    document.documentElement.classList.toggle("dark", Boolean(isDark));
    document.documentElement.style.colorScheme = isDark ? "dark" : "light";
  } catch {}
})();
