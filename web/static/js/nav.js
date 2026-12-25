(function () {
  // inp-js only gates JS-only/no-JS visibility. Reveal hiding is gated
  // on inp-anim (anim.js) so a failed anim.js can never hide content.
  document.documentElement.classList.add("inp-js");

  // HTMX history snapshots are disabled in the htmx-config meta
  // (historyCacheSize: 0); also purge snapshots written by older builds
  // so an authenticated page can never reappear via Back after logout
  // on a shared computer.
  function clearHtmxHistoryCache() {
    try {
      var keys = [];
      for (var i = 0; i < window.sessionStorage.length; i++) {
        var key = window.sessionStorage.key(i);
        if (key && key.indexOf("htmx-history-cache") === 0) keys.push(key);
      }
      keys.forEach(function (key) {
        window.sessionStorage.removeItem(key);
      });
    } catch (_) {}
  }
  clearHtmxHistoryCache();
  document.addEventListener(
    "submit",
    function (evt) {
      var form = evt.target;
      if (!form || typeof form.getAttribute !== "function") return;
      var action = form.getAttribute("action") || "";
      if (action === "/logout" || action.endsWith("/logout")) {
        clearHtmxHistoryCache();
      }
    },
    true
  );
  var dropdownToggles = document.querySelectorAll("[data-dropdown-toggle]");
  var mobileOpenBtn = document.querySelector("[data-mobile-menu-open]");
  var mobileDrawer = document.getElementById("mobile-nav-drawer");
  var mobileCloseBtns = document.querySelectorAll("[data-mobile-menu-close]");
  var lastFocusedBeforeDrawer = null;

  function closeAllDropdowns(restoreToggle) {
    dropdownToggles.forEach(function (btn) {
      var targetId = btn.getAttribute("aria-controls");
      var menu = targetId ? document.getElementById(targetId) : null;
      var wasOpen = btn.getAttribute("aria-expanded") === "true";
      btn.setAttribute("aria-expanded", "false");
      if (menu) {
        menu.classList.add("hidden");
      }
      if (restoreToggle && wasOpen) {
        btn.focus();
      }
    });
  }

  dropdownToggles.forEach(function (btn) {
    btn.addEventListener("click", function (e) {
      e.stopPropagation();
      var targetId = btn.getAttribute("aria-controls");
      var menu = targetId ? document.getElementById(targetId) : null;
      if (!menu) return;
      var isOpen = btn.getAttribute("aria-expanded") === "true";
      closeAllDropdowns(false);
      if (!isOpen) {
        btn.setAttribute("aria-expanded", "true");
        menu.classList.remove("hidden");
      }
    });
  });

  document.addEventListener("click", function (e) {
    var insideDropdown = e.target.closest("[data-dropdown-root]");
    if (!insideDropdown) {
      closeAllDropdowns(false);
    }
  });

  function openMobileDrawer() {
    if (!mobileDrawer) return;
    lastFocusedBeforeDrawer = document.activeElement;
    mobileDrawer.classList.remove("hidden");
    document.body.style.overflow = "hidden";
    if (mobileOpenBtn) {
      mobileOpenBtn.setAttribute("aria-expanded", "true");
    }
    var closeBtn = mobileDrawer.querySelector("button[data-mobile-menu-close]");
    if (closeBtn) {
      closeBtn.focus();
    }
  }

  function closeMobileDrawer(restoreFocus) {
    if (!mobileDrawer || mobileDrawer.classList.contains("hidden")) return;
    mobileDrawer.classList.add("hidden");
    document.body.style.overflow = "";
    if (mobileOpenBtn) {
      mobileOpenBtn.setAttribute("aria-expanded", "false");
    }
    if (restoreFocus) {
      if (mobileOpenBtn) {
        mobileOpenBtn.focus();
      } else if (lastFocusedBeforeDrawer && typeof lastFocusedBeforeDrawer.focus === "function") {
        lastFocusedBeforeDrawer.focus();
      }
    }
  }

  if (mobileOpenBtn) {
    mobileOpenBtn.addEventListener("click", openMobileDrawer);
  }

  mobileCloseBtns.forEach(function (el) {
    el.addEventListener("click", function () {
      closeMobileDrawer(true);
    });
  });

  if (mobileDrawer) {
    mobileDrawer.querySelectorAll("[data-mobile-menu-link]").forEach(function (link) {
      link.addEventListener("click", function () {
        closeMobileDrawer(false);
      });
    });
  }


  function trapDrawerFocus(e, drawer) {
    if (e.key !== "Tab" || !drawer || drawer.classList.contains("hidden")) return false;
    var focusable = drawer.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])');
    var visible = Array.prototype.filter.call(focusable, function (el) { return el.offsetParent !== null || el === document.activeElement; });
    if (!visible.length) { e.preventDefault(); return true; }
    var first = visible[0], last = visible[visible.length - 1];
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); return true; }
    if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); return true; }
    if (!drawer.contains(document.activeElement)) { e.preventDefault(); first.focus(); return true; }
    return false;
  }

  document.addEventListener("keydown", function (e) {
    if (trapDrawerFocus(e, mobileDrawer)) return;
    trapDrawerFocus(e, workspaceMobileSidebar);
  });

  window.addEventListener("resize", function () {
    if (window.innerWidth >= 1024) closeMobileDrawer(false);
  });

  document.querySelectorAll("[data-scroll-top]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var reduceMotion = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
      window.scrollTo({
        top: 0,
        behavior: reduceMotion ? "auto" : "smooth"
      });
    });
  });

  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") {
      closeAllDropdowns(true);
      closeMobileDrawer(true);
      closeWorkspaceMobileSidebar(true);
    }
  });

  // Workspace sidebar toggle (desktop collapse + mobile drawer)
  var sidebarToggleBtn = document.querySelector("[data-sidebar-toggle]");
  var desktopSidebar = document.getElementById("workspace-sidebar");
  var workspaceMobileSidebar = document.getElementById("workspace-mobile-sidebar");
  var workspaceMobileCloseBtns = document.querySelectorAll("[data-sidebar-mobile-close]");
  var sidebarStorageKey = "inpartner_sidebar_collapsed";
  var lastFocusedBeforeSidebar = null;

  function isDesktopViewport() {
    return window.innerWidth >= 1024;
  }

  function isDesktopSidebarCollapsed() {
    return desktopSidebar ? desktopSidebar.classList.contains("lg:hidden") : false;
  }

  function isWorkspaceMobileOpen() {
    return workspaceMobileSidebar ? !workspaceMobileSidebar.classList.contains("hidden") : false;
  }

  function syncSidebarAria() {
    if (!sidebarToggleBtn) return;
    if (isDesktopViewport()) {
      sidebarToggleBtn.setAttribute("aria-controls", "workspace-sidebar");
      sidebarToggleBtn.setAttribute("aria-expanded", isDesktopSidebarCollapsed() ? "false" : "true");
    } else {
      sidebarToggleBtn.setAttribute("aria-controls", "workspace-mobile-sidebar");
      sidebarToggleBtn.setAttribute("aria-expanded", isWorkspaceMobileOpen() ? "true" : "false");
    }
  }

  function applyDesktopSidebarState(collapsed) {
    if (!desktopSidebar) return;
    desktopSidebar.classList.toggle("lg:flex", !collapsed);
    desktopSidebar.classList.toggle("lg:hidden", collapsed);
    syncSidebarAria();
  }

  function openWorkspaceMobileSidebar() {
    if (!workspaceMobileSidebar) return;
    lastFocusedBeforeSidebar = document.activeElement;
    workspaceMobileSidebar.classList.remove("hidden");
    document.body.style.overflow = "hidden";
    syncSidebarAria();
    var closeBtn = workspaceMobileSidebar.querySelector("button[data-sidebar-mobile-close]");
    if (closeBtn && typeof closeBtn.focus === "function") {
      closeBtn.focus();
    }
  }

  function closeWorkspaceMobileSidebar(restoreFocus) {
    if (!workspaceMobileSidebar || workspaceMobileSidebar.classList.contains("hidden")) return;
    workspaceMobileSidebar.classList.add("hidden");
    document.body.style.overflow = "";
    syncSidebarAria();
    if (restoreFocus) {
      if (sidebarToggleBtn && !isDesktopViewport()) {
        sidebarToggleBtn.focus();
      } else if (lastFocusedBeforeSidebar && typeof lastFocusedBeforeSidebar.focus === "function") {
        lastFocusedBeforeSidebar.focus();
      }
    }
  }

  function readSidebarCookie() {
    var match = document.cookie.match(
      new RegExp("(?:^|; )" + sidebarStorageKey + "=([^;]*)")
    );
    return match ? match[1] === "1" : null;
  }

  if (desktopSidebar && sidebarToggleBtn) {
    // The server renders the persisted state from the cookie, so this
    // only migrates a legacy localStorage value once; applying the
    // cookie state again is a no-op and cannot flash.
    var initialCollapsed = readSidebarCookie();
    if (initialCollapsed === null) {
      try {
        initialCollapsed =
          window.localStorage.getItem(sidebarStorageKey) === "1";
      } catch (_) {
        initialCollapsed = false;
      }
      document.cookie =
        sidebarStorageKey +
        "=" +
        (initialCollapsed ? "1" : "0") +
        "; path=/; max-age=31536000; samesite=lax";
    }
    applyDesktopSidebarState(initialCollapsed);

    sidebarToggleBtn.addEventListener("click", function () {
      if (isDesktopViewport()) {
        var nextCollapsed = !isDesktopSidebarCollapsed();
        applyDesktopSidebarState(nextCollapsed);
        document.cookie =
          sidebarStorageKey +
          "=" +
          (nextCollapsed ? "1" : "0") +
          "; path=/; max-age=31536000; samesite=lax";
        try {
          window.localStorage.removeItem(sidebarStorageKey);
        } catch (_) {}
      } else {
        if (isWorkspaceMobileOpen()) {
          closeWorkspaceMobileSidebar(true);
        } else {
          openWorkspaceMobileSidebar();
        }
      }
    });

    window.addEventListener("resize", function () {
      if (isDesktopViewport() && isWorkspaceMobileOpen()) {
        workspaceMobileSidebar.classList.add("hidden");
        document.body.style.overflow = "";
      }
      syncSidebarAria();
    });
  }

  workspaceMobileCloseBtns.forEach(function (el) {
    el.addEventListener("click", function () {
      closeWorkspaceMobileSidebar(true);
    });
  });

  if (workspaceMobileSidebar) {
    workspaceMobileSidebar.querySelectorAll("a[href]").forEach(function (link) {
      link.addEventListener("click", function () {
        closeWorkspaceMobileSidebar(false);
      });
    });
  }

  // Global HTMX behaviour: error-partial swapping, aria-busy, focus
  // restoration after swaps, and the fallback error banner.
  var globalHtmxError = document.getElementById("global-htmx-error");

  function isCatalogScopedEvent(evt) {
    if (!document.getElementById("catalog-error")) return false;
    var target = evt.detail && evt.detail.elt;
    if (!target || typeof target.closest !== "function") return false;
    return Boolean(target.closest("#catalog-filter-form") || target.closest("#catalog-results"));
  }

  function swapTarget(detail) {
    if (!detail) return null;
    return (
      detail.target ||
      (detail.requestConfig && detail.requestConfig.target) ||
      null
    );
  }

  // The element that had focus before a swap, when it lived inside the
  // swapped region: if the swap removes it, focus would fall to <body>
  // and keyboard/screen-reader users lose their place.
  var focusInsideSwap = null;

  document.body.addEventListener("htmx:beforeRequest", function (evt) {
    if (globalHtmxError) globalHtmxError.classList.add("hidden");
    var target = swapTarget(evt.detail);
    if (target && typeof target.setAttribute === "function") {
      target.setAttribute("aria-busy", "true");
    }
  });

  document.body.addEventListener("htmx:beforeSwap", function (evt) {
    var detail = evt.detail || {};
    var target = swapTarget(detail);
    var active = document.activeElement;
    focusInsideSwap =
      target && active && active !== document.body &&
      typeof target.contains === "function" && target.contains(active)
        ? target
        : null;

    // Error partials (a table/form fragment carrying its own alert,
    // rendered with a 4xx/5xx status) must swap in so the user sees the
    // real message; HTMX would otherwise drop them and only the generic
    // "check your connection" banner would show. Full error documents
    // and plain-text errors are never swapped into a fragment target.
    var xhr = detail.xhr;
    if (xhr && xhr.status >= 400) {
      var contentType =
        (typeof xhr.getResponseHeader === "function" &&
          xhr.getResponseHeader("Content-Type")) ||
        "";
      var body = String(detail.serverResponse || "").replace(/^\s+/, "");
      var isFragment =
        contentType.indexOf("text/html") !== -1 &&
        !/^<!doctype/i.test(body) &&
        !/^<html[\s>]/i.test(body);
      if (isFragment) {
        detail.shouldSwap = true;
        detail.isError = false;
        detail.ignoreTitle = true;
      }
    }
  });

  document.body.addEventListener("htmx:afterSwap", function (evt) {
    if (globalHtmxError) globalHtmxError.classList.add("hidden");
    var detail = evt.detail || {};
    var target = swapTarget(detail);
    if (target && typeof target.removeAttribute === "function") {
      target.removeAttribute("aria-busy");
    }
    var swapStyle =
      detail.swapSpec && detail.swapSpec.swapStyle
        ? detail.swapSpec.swapStyle
        : "";
    var appendSwap = swapStyle === "beforeend" || swapStyle === "afterend";
    if (!focusInsideSwap || appendSwap) {
      focusInsideSwap = null;
      return;
    }
    var scope = focusInsideSwap;
    focusInsideSwap = null;
    if (!scope.isConnected && scope.id) {
      scope = document.getElementById(scope.id) || scope;
    }
    var active = document.activeElement;
    if (active && active !== document.body && active.isConnected) return;
    var candidate =
      (typeof scope.querySelector === "function" &&
        (scope.querySelector("[data-focus-after-swap]") ||
          scope.querySelector('[role="alert"]') ||
          scope.querySelector("[data-catalog-summary]"))) ||
      scope;
    if (candidate && typeof candidate.focus === "function") {
      if (!candidate.hasAttribute("tabindex")) {
        candidate.setAttribute("tabindex", "-1");
      }
      candidate.focus({ preventScroll: true });
    }
  });

  document.body.addEventListener("htmx:afterRequest", function (evt) {
    var target = swapTarget(evt.detail);
    if (target && typeof target.removeAttribute === "function") {
      target.removeAttribute("aria-busy");
    }
  });

  var globalHtmxErrorText =
    globalHtmxError && globalHtmxError.querySelector("[data-htmx-error-text]");
  var defaultHtmxError = globalHtmxErrorText ? globalHtmxErrorText.textContent : "";

  // A rejected form (wrong password, invalid input) answers with a full page
  // that is not swapped in: replacing <body> would drop the listeners bound
  // above and everything typed so far. Its message is shown here instead.
  function serverErrorMessage(xhr) {
    if (!xhr || !xhr.responseText || typeof DOMParser !== "function") return "";
    var type =
      (typeof xhr.getResponseHeader === "function" &&
        xhr.getResponseHeader("Content-Type")) ||
      "";
    if (type.indexOf("text/html") === -1) return "";
    var page = new DOMParser().parseFromString(xhr.responseText, "text/html");
    var found = page.querySelector(
      '[role="alert"]:not(.hidden):not([hidden]), [data-error-message]'
    );
    return found ? found.textContent.trim() : "";
  }

  function showGlobalHtmxError(evt) {
    if (!globalHtmxError || isCatalogScopedEvent(evt)) return;
    if (globalHtmxErrorText) {
      globalHtmxErrorText.textContent =
        serverErrorMessage(evt.detail && evt.detail.xhr) || defaultHtmxError;
    }
    globalHtmxError.classList.remove("hidden");
    // The banner sits at the top of the page, the form may be far below.
    if (typeof globalHtmxError.scrollIntoView === "function") {
      globalHtmxError.scrollIntoView({ block: "center" });
    }
  }
  document.body.addEventListener("htmx:responseError", showGlobalHtmxError);
  document.body.addEventListener("htmx:sendError", showGlobalHtmxError);
  document.body.addEventListener("htmx:timeout", showGlobalHtmxError);

  if (globalHtmxError) {
    globalHtmxError.querySelectorAll("[data-htmx-error-dismiss]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        globalHtmxError.classList.add("hidden");
      });
    });
  }

  document.addEventListener("click", function (evt) {
    var btn = evt.target && evt.target.closest ? evt.target.closest("[data-toggle-password]") : null;
    if (!btn) return;
    var inputId = btn.getAttribute("data-toggle-password");
    if (!inputId) return;
    var input = document.getElementById(inputId);
    if (!input) return;
    var show = input.type === "password";
    input.type = show ? "text" : "password";
    btn.setAttribute("aria-pressed", show ? "true" : "false");
    btn.setAttribute("aria-label", show ? "Sembunyikan kata sandi" : "Tampilkan kata sandi");
    btn.textContent = show ? "Tutup" : "Lihat";
  });

  document.addEventListener("submit", function (evt) {
    var form = evt.target;
    if (!form || !form.matches || !form.matches("form[data-submit-once]")) return;
    var submitBtn = form.querySelector('button[type="submit"]');
    if (!submitBtn) return;
    if (submitBtn.disabled) {
      evt.preventDefault();
      return;
    }
    var loadingLabel = submitBtn.getAttribute("data-loading-label");
    submitBtn.disabled = true;
    submitBtn.setAttribute("aria-busy", "true");
    if (loadingLabel) {
      submitBtn.textContent = loadingLabel;
    }
  });

  // On phones the course tabs scroll sideways: bring the current one into view.
  var tab = document.querySelector(".inp-tabs [aria-current]");
  if (tab && tab.parentElement) {
    tab.parentElement.scrollLeft = tab.offsetLeft - tab.parentElement.offsetLeft - 16;
  }
})();
