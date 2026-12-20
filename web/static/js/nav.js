(function () {
  document.documentElement.classList.add("inp-js");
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

  // Global HTMX request error banner (fallback outside catalog view)
  var globalHtmxError = document.getElementById("global-htmx-error");
  if (globalHtmxError) {
    function isCatalogScopedEvent(evt) {
      if (!document.getElementById("catalog-error")) return false;
      var target = evt.detail && evt.detail.elt;
      if (!target || typeof target.closest !== "function") return false;
      return Boolean(target.closest("#catalog-filter-form") || target.closest("#catalog-results"));
    }

    document.body.addEventListener("htmx:beforeRequest", function () {
      globalHtmxError.classList.add("hidden");
    });
    document.body.addEventListener("htmx:afterSwap", function () {
      globalHtmxError.classList.add("hidden");
    });
    document.body.addEventListener("htmx:responseError", function (evt) {
      if (isCatalogScopedEvent(evt)) return;
      globalHtmxError.classList.remove("hidden");
    });
    document.body.addEventListener("htmx:sendError", function (evt) {
      if (isCatalogScopedEvent(evt)) return;
      globalHtmxError.classList.remove("hidden");
    });

    globalHtmxError.querySelectorAll("[data-htmx-error-dismiss]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        globalHtmxError.classList.add("hidden");
      });
    });
  }
})();
