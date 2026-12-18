(function () {
  var resultsEl = document.getElementById("catalog-results");
  var errorEl = document.getElementById("catalog-error");
  var retryBtn = document.querySelector("[data-catalog-retry]");

  if (!resultsEl || !errorEl) return;

  function isCatalogRequest(detail) {
    if (!detail) return false;
    var target = detail.target || (detail.requestConfig && detail.requestConfig.target);
    if (target && (target === resultsEl || resultsEl.contains(target))) {
      return true;
    }
    var elt = detail.elt;
    return Boolean(elt && (elt === resultsEl || resultsEl.contains(elt) || elt.closest("#catalog-filter-form")));
  }

  document.body.addEventListener("htmx:beforeRequest", function (evt) {
    if (isCatalogRequest(evt.detail)) {
      errorEl.classList.add("hidden");
    }
  });

  document.body.addEventListener("htmx:afterSwap", function (evt) {
    if (isCatalogRequest(evt.detail)) {
      errorEl.classList.add("hidden");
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
