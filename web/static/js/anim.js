(function () {
  "use strict";

  var root = document.documentElement;
  var reduceMotion =
    window.matchMedia &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  // Reveal hiding in CSS is gated on this class (added only here, never
  // by nav.js), so content stays fully visible when JavaScript is off
  // or this script fails to load.
  root.classList.add("inp-anim");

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
    // Modulo one catalog page so infinite-scroll appends stagger like
    // the first page instead of all waiting the maximum delay.
    return Math.min(index % 12, 6) * 70;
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
      // Already on screen when this script ran (above the fold, or an
      // HTMX swap into view): reveal instantly with no animation, so
      // content the user may already have seen never flashes out and
      // back in. Only below-the-fold elements get the scroll reveal.
      var rect = el.getBoundingClientRect();
      if (rect.top < window.innerHeight && rect.bottom > 0) {
        el.classList.add("inp-in", "inp-instant");
        return;
      }
      observer.observe(el);
    });
  }

  watchReveals(document);

  /* Lazy images fade in once loaded. Already-complete images (cache)
     show immediately; errors and a safety timeout reveal too, so an
     image can never stay invisible. */
  function watchLazyImages(scope) {
    scope.querySelectorAll("img.inp-lazy-img:not(.inp-loaded)").forEach(function (img) {
      function done() {
        img.classList.add("inp-loaded");
      }
      if (img.complete) {
        done();
        return;
      }
      img.addEventListener("load", done, { once: true });
      img.addEventListener("error", done, { once: true });
      window.setTimeout(done, 4000);
    });
  }
  watchLazyImages(document);

  // Content swapped in by HTMX (catalog results, infinite-scroll cards,
  // tables, player) gets the same reveal/lazy treatment. Watching the
  // whole body covers outerHTML swaps whose target was replaced.
  document.body.addEventListener("htmx:afterSwap", function () {
    watchReveals(document.body);
    watchLazyImages(document.body);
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
