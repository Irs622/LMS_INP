(function () {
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
    var closeBtn = mobileDrawer.querySelector("[data-mobile-menu-close]");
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
    }
  });
})();
