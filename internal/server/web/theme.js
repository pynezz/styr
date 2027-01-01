// Loaded before the page is drawn, so that it never shows up in the wrong
// colours first.
(() => {
  const themes = [["light", "Light"], ["dim", "Semi-dark"], ["dark", "Dark"]];
  const night = matchMedia("(prefers-color-scheme: dark)");
  // A cookie, because every project has its own port and only cookies are
  // shared between those. Without one it follows the system.
  const saved = () => /(?:^|; )styr_theme=(light|dim|dark)(?:;|$)/.exec(document.cookie)?.[1];
  const show = () => {
    const at = themes.findIndex(([id]) => id === (saved() || (night.matches ? "dark" : "light")));
    document.documentElement.dataset.theme = themes[at][0];
    const slider = document.getElementById("theme");
    if (!slider) return;
    slider.value = at;
    slider.setAttribute("aria-valuetext", themes[at][1]);
    document.getElementById("themename").textContent = themes[at][1];
  };
  show();
  night.addEventListener("change", show);
  document.addEventListener("visibilitychange", show); // another tab may have changed it
  document.addEventListener("DOMContentLoaded", () => {
    show();
    document.getElementById("theme").addEventListener("input", (e) => {
      document.cookie = `styr_theme=${themes[e.target.value][0]}; path=/; max-age=31536000; samesite=strict`;
      show();
    });
  });
})();
