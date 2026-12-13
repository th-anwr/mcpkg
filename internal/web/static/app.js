// Progressive enhancement only: tabs, copy buttons, README table widths and
// the account menu.
// Pages work without JS.
(function () {
  var root = document.documentElement;
  root.classList.add("js");

  document.querySelectorAll("[data-tabs]").forEach(function (box) {
    var buttons = box.querySelectorAll(":scope > .ctabs-list > [role=tab]");
    buttons.forEach(function (btn) {
      btn.addEventListener("click", function () {
        buttons.forEach(function (b) {
          var on = b === btn;
          b.setAttribute("aria-selected", on ? "true" : "false");
          var panel = document.getElementById(b.dataset.tab);
          if (panel) {
            if (on) panel.removeAttribute("data-hidden");
            else panel.setAttribute("data-hidden", "");
          }
        });
      });
    });
  });

  // The Connect menu on a server's page is a <details>, so it works without
  // JS. Result rows link to the page as #connect-menu, which opens it; no
  // element has that id, so the page still opens at the top. A click outside
  // the menu, or Escape, closes it.
  var connect = document.querySelector("details.connect-menu");
  if (connect) {
    if (location.hash === "#connect-menu") connect.open = true;
    document.addEventListener("click", function (e) {
      if (connect.open && !connect.contains(e.target)) connect.open = false;
    });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && connect.open) {
        connect.open = false;
        connect.querySelector("summary").focus();
      }
    });
  }

  // README tables: cells holding a sentence keep a readable width, so a wide
  // table scrolls inside its box instead of squeezing that column.
  document.querySelectorAll(".markdown .table-wrap td").forEach(function (td) {
    if ((td.textContent || "").trim().length > 40) td.classList.add("prose");
  });

  document.querySelectorAll("[data-copy]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var code = btn.parentElement.querySelector("code");
      if (!code) return;
      var text = code.innerText;
      var done = function () {
        var old = btn.textContent;
        btn.textContent = "Copied";
        setTimeout(function () { btn.textContent = old; }, 1200);
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(done, function () {});
      } else {
        var ta = document.createElement("textarea");
        ta.value = text;
        document.body.appendChild(ta);
        ta.select();
        try { document.execCommand("copy"); done(); } catch (e) {}
        document.body.removeChild(ta);
      }
    });
  });

  // The account menu in the top bar is a <details>, so it opens without JS.
  // Close it on a click outside it, on a link in it (on the dashboard,
  // Account settings only changes the #hash, so the page stays), or on
  // Escape.
  var menu = document.querySelector("[data-account-menu]");
  if (menu) {
    document.addEventListener("click", function (e) {
      if (!menu.open) return;
      if (!menu.contains(e.target) || (e.target.closest && e.target.closest(".acct-pop a"))) menu.open = false;
    });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && menu.open) {
        menu.open = false;
        menu.querySelector("summary").focus();
      }
    });
  }
})();
