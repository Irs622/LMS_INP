(function () {
  var resultsEl = document.getElementById("catalog-results");
  var errorEl = document.getElementById("catalog-error");
  var retryBtn = document.querySelector("[data-catalog-retry]");

  if (!resultsEl || !errorEl) return;

  // Race guard: a filter change supersedes any in-flight infinite
  // -scroll (sentinel) request. hx-sync="#catalog-results:replace/drop"
  // already queues them against each other; this generation counter is
  // the belt-and-braces that also drops a sentinel response that was
  // already on the wire when the filter changed, so stale cards can
  // never append into the freshly filtered grid.
  var filterGeneration = 0;
  var sentinelXhr = null;

  function isSentinelRequest(detail) {
    var elt = detail && detail.elt;
    return Boolean(
      elt &&
        typeof elt.closest === "function" &&
        elt.closest("#catalog-sentinel")
    );
  }

  function isFilterRequest(detail) {
    if (!detail || isSentinelRequest(detail)) return false;
    var target =
      detail.target || (detail.requestConfig && detail.requestConfig.target);
    return target === resultsEl;
  }

  function isCatalogRequest(detail) {
    if (!detail) return false;
    var target =
      detail.target || (detail.requestConfig && detail.requestConfig.target);
    if (target && (target === resultsEl || resultsEl.contains(target))) {
      return true;
    }
    var elt = detail.elt;
    return Boolean(
      elt &&
        (elt === resultsEl ||
          resultsEl.contains(elt) ||
          (typeof elt.closest === "function" &&
            elt.closest("#catalog-filter-form")))
    );
  }

  // "Atur ulang filter" swaps in the unfiltered results; the form
  // itself lives outside #catalog-results, so reset its fields too,
  // otherwise the search box/topic/sort keep showing the old filter
  // while the grid (and URL) say otherwise.
  function resetFilterForm() {
    var form = document.getElementById("catalog-filter-form");
    if (!form) return;
    var search = form.querySelector('[name="q"]');
    if (search) search.value = "";
    var topic = form.querySelector('[name="topic"]');
    if (topic) topic.value = "";
    var sort = document.getElementById("catalog-sort");
    if (sort) sort.value = "recommended";
  }

  document.body.addEventListener("htmx:beforeRequest", function (evt) {
    var detail = evt.detail;
    if (!isCatalogRequest(detail)) return;
    errorEl.classList.add("hidden");
    if (isSentinelRequest(detail)) {
      detail.elt.__catalogGeneration = filterGeneration;
      sentinelXhr = detail.xhr || null;
      return;
    }
    if (isFilterRequest(detail)) {
      filterGeneration += 1;
      if (sentinelXhr && typeof sentinelXhr.abort === "function") {
        sentinelXhr.abort();
      }
      sentinelXhr = null;
      if (
        detail.elt &&
        typeof detail.elt.hasAttribute === "function" &&
        detail.elt.hasAttribute("data-catalog-reset")
      ) {
        resetFilterForm();
      }
    }
  });

  document.body.addEventListener("htmx:beforeSwap", function (evt) {
    var detail = evt.detail;
    if (
      isSentinelRequest(detail) &&
      detail.elt &&
      typeof detail.elt.__catalogGeneration === "number" &&
      detail.elt.__catalogGeneration !== filterGeneration
    ) {
      // Stale sentinel response from before the last filter change.
      evt.preventDefault();
    }
  });

  document.body.addEventListener("htmx:afterSwap", function (evt) {
    if (!isCatalogRequest(evt.detail)) return;
    errorEl.classList.add("hidden");
    sentinelXhr = null;
    // One polite announcement per filter change, from the persistent
    // live region outside the swapped area. Infinite-scroll appends
    // stay silent: announcing every scroll step is noise.
    if (isFilterRequest(evt.detail)) {
      var statusEl = document.getElementById("catalog-live-status");
      var summaryEl = resultsEl.querySelector("[data-catalog-summary]");
      if (statusEl && summaryEl) {
        statusEl.textContent = summaryEl.textContent.trim();
      }
    }
  });

  document.body.addEventListener("htmx:responseError", function (evt) {
    if (isCatalogRequest(evt.detail)) {
      errorEl.classList.remove("hidden");
    }
  });

  document.body.addEventListener("htmx:sendError", function (evt) {
    if (isCatalogRequest(evt.detail)) {
      errorEl.classList.remove("hidden");
    }
  });

  if (retryBtn) {
    retryBtn.addEventListener("click", function () {
      window.location.reload();
    });
  }
})();
