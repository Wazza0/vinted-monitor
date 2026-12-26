// Loaded synchronously in <head> so the saved theme applies before first paint.
(() => {
  let theme = "dark";
  try {
    if (localStorage.getItem("vmh.theme") === '"light"') theme = "light";
  } catch {
    // Storage can be blocked; dark is the default either way.
  }
  document.documentElement.dataset.theme = theme;
})();
