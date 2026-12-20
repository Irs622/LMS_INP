(function () {
  "use strict";

  var root = document.documentElement;
  var reduceMotion =
    window.matchMedia &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  // Reveal hiding in CSS is gated on this class, so content stays fully
  // visible when JavaScript is off or this script fails to load.
  root.classList.add("inp-js");

  /* Header shadow once the page scrolls. */
  var ticking = false;
  function syncHeaderShadow() {
    root.classList.toggle("inp-scrolled", window.scrollY > 8);
    ticking = false;
  }
  window.addEventListener(
    "scroll",
    function () {
      if (!ticking) {
        ticking = true;
        window.requestAnimationFrame(syncHeaderShadow);
      }
    },
    { passive: true }
  );
  syncHeaderShadow();

  /* Scroll reveal: fade-up once, staggered among siblings. */
  var revealSelector = "[data-reveal]:not(.inp-in)";

  function showAll(scope) {
    scope.querySelectorAll(revealSelector).forEach(function (el) {
      el.classList.add("inp-in");
    });
  }

  function staggerDelay(el) {
    var parent = el.parentElement;
    if (!parent) return 0;
    var siblings = parent.querySelectorAll(":scope > [data-reveal]");
    var index = Array.prototype.indexOf.call(siblings, el);
    if (index <= 0) return 0;
    return Math.min(index, 6) * 70;
  }

  var observer = null;
  if (!reduceMotion && "IntersectionObserver" in window) {
    observer = new IntersectionObserver(
      function (entries) {
        entries.forEach(function (entry) {
          if (!entry.isIntersecting) return;
          var el = entry.target;
          var delay = staggerDelay(el);
          if (delay > 0) {
            el.style.setProperty("--inp-delay", delay + "ms");
          }
          el.classList.add("inp-in");
          observer.unobserve(el);
        });
      },
      // Near-zero threshold: tall section containers can never reach a
      // large visible ratio, and fast scrolling must not skip them.
      { threshold: 0.01, rootMargin: "0px 0px -4% 0px" }
    );
  }

  function watchReveals(scope) {
    if (!observer) {
      showAll(scope);
      return;
    }
    scope.querySelectorAll(revealSelector).forEach(function (el) {
      observer.observe(el);
    });
  }

  watchReveals(document);

  // Content swapped in by HTMX (catalog results, tables, player) gets the
  // same reveal treatment instead of appearing abruptly.
  document.body.addEventListener("htmx:afterSwap", function (evt) {
    var target = evt.detail && evt.detail.target;
    if (target && target.querySelectorAll) {
      watchReveals(target);
    }
  });

  // If the observer never fires for an element already on screen (for
  // example after a bfcache restore), reveal what is in view on pageshow.
  window.addEventListener("pageshow", function () {
    document.querySelectorAll(revealSelector).forEach(function (el) {
      var rect = el.getBoundingClientRect();
      if (rect.top < window.innerHeight && rect.bottom > 0) {
        el.classList.add("inp-in");
        if (observer) observer.unobserve(el);
      }
    });
  });
})();
