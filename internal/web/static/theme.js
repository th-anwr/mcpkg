// Theme: loaded without defer in <head>, so a saved choice applies before the
// first paint. With no saved choice the page follows the system setting.
// A [data-theme-toggle] button switches between light and dark; picking the
// system's own theme forgets the choice again.
(function () {
  var KEY = 'mcpkg-theme';
  var root = document.documentElement;
  var media = window.matchMedia ? window.matchMedia('(prefers-color-scheme: dark)') : null;
  var choice = '';
  try {
    var t = localStorage.getItem(KEY);
    if (t === 'light' || t === 'dark') choice = t;
  } catch (e) { /* storage off: follow the system */ }

  function system() { return media && media.matches ? 'dark' : 'light'; }
  function effective() { return choice || system(); }
  function apply() {
    if (choice) root.setAttribute('data-theme', choice);
    else root.removeAttribute('data-theme');
  }
  function label(btn) {
    var next = effective() === 'dark' ? 'light' : 'dark';
    btn.setAttribute('aria-label', 'Switch to ' + next + ' theme');
    btn.setAttribute('title', 'Switch to ' + next + ' theme');
  }

  apply();

  document.addEventListener('DOMContentLoaded', function () {
    var buttons = document.querySelectorAll('[data-theme-toggle]');
    var relabel = function () { buttons.forEach(label); };
    buttons.forEach(function (btn) {
      btn.addEventListener('click', function () {
        var next = effective() === 'dark' ? 'light' : 'dark';
        choice = next === system() ? '' : next;
        try {
          if (choice) localStorage.setItem(KEY, choice);
          else localStorage.removeItem(KEY);
        } catch (e) { /* storage off: the choice lasts for this page only */ }
        apply();
        relabel();
      });
    });
    relabel();
    if (media && media.addEventListener) media.addEventListener('change', relabel);
  });
})();
