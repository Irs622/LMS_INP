(function () {
  var nodes = document.querySelectorAll("[data-expires-at]");
  var form = document.querySelector("[data-attempt-form]");
  if (!nodes.length && !form) return;

  var submitting = false;
  // Autosave state machine. revision bumps on every answer change;
  // savedRevision is the newest revision the server acknowledged. A
  // single in-flight request is enforced: overlapping saves could land
  // out of order and an older payload would overwrite newer answers
  // (the server replaces the whole draft set per save).
  var revision = 0;
  var savedRevision = 0;
  var inFlight = false;
  var inFlightRevision = 0;
  var abortInFlight = null;
  var saveTimer = null;
  var retryTimer = null;
  var statusEl = form ? form.querySelector("[data-autosave-status]") : null;

  function setStatus(text) {
    if (statusEl) statusEl.textContent = text;
  }

  function isDirty() {
    return revision > savedRevision;
  }

  function autosave() {
    if (!form || submitting || inFlight || !isDirty()) return;
    var url = form.getAttribute("data-autosave-url");
    if (!url || typeof fetch !== "function") return;
    inFlight = true;
    inFlightRevision = revision;
    setStatus("Menyimpan jawaban…");
    var controller =
      typeof AbortController === "function" ? new AbortController() : null;
    abortInFlight = controller
      ? function () {
          controller.abort();
        }
      : null;
    fetch(url, {
      method: "POST",
      body: new FormData(form),
      credentials: "same-origin",
      keepalive: true,
      signal: controller ? controller.signal : undefined,
      headers: { "X-Requested-With": "fetch" }
    })
      .then(function (res) {
        inFlight = false;
        abortInFlight = null;
        if (res.ok) {
          if (inFlightRevision > savedRevision) {
            savedRevision = inFlightRevision;
          }
          if (isDirty()) {
            // Answers changed while saving: persist the newer set now
            // instead of waiting for the next debounce/interval.
            autosave();
          } else {
            setStatus("Jawaban tersimpan otomatis.");
          }
        } else if (res.status === 410) {
          setStatus("Waktu pengerjaan telah habis.");
        } else {
          setStatus("Gagal menyimpan otomatis. Periksa koneksi Anda.");
          scheduleRetry();
        }
      })
      .catch(function () {
        inFlight = false;
        abortInFlight = null;
        // Intentional abort from flushAutosave (beacon carries the
        // newer answers) or a real submit: not a save failure.
        if (submitting || !isDirty()) return;
        setStatus("Gagal menyimpan otomatis. Periksa koneksi Anda.");
        scheduleRetry();
      });
  }

  function scheduleRetry() {
    if (retryTimer || submitting) return;
    retryTimer = setTimeout(function () {
      retryTimer = null;
      autosave();
    }, 5000);
  }

  function scheduleAutosave() {
    revision += 1;
    setStatus("Jawaban belum tersimpan…");
    if (saveTimer) clearTimeout(saveTimer);
    saveTimer = setTimeout(autosave, 800);
  }

  // Last-chance flush when the page is being hidden or unloaded
  // (mobile tab kill, navigation): sendBeacon survives unload. If a
  // save is in flight with an older revision, abort it first so it
  // cannot land after the beacon and overwrite the newer answers.
  function flushAutosave() {
    if (!form || submitting || !isDirty()) return;
    var url = form.getAttribute("data-autosave-url");
    if (!url) return;
    if (inFlight && inFlightRevision >= revision) return;
    if (inFlight && abortInFlight) abortInFlight();
    inFlight = false;
    abortInFlight = null;
    var sent = false;
    if (typeof navigator !== "undefined" && navigator.sendBeacon) {
      sent = navigator.sendBeacon(url, new FormData(form));
    }
    if (!sent && typeof fetch === "function") {
      // keepalive fetch usually survives unload, but only a queued
      // beacon counts as saved: on visibility-hidden the page may come
      // back, and a failed fetch must still retry.
      fetch(url, {
        method: "POST",
        body: new FormData(form),
        credentials: "same-origin",
        keepalive: true,
        headers: { "X-Requested-With": "fetch" }
      })
        .then(function (res) {
          if (res.ok) savedRevision = revision;
        })
        .catch(function () {});
      return;
    }
    if (sent) savedRevision = revision;
  }

  if (form) {
    form.addEventListener("change", scheduleAutosave);
    setInterval(autosave, 15000);
    form.addEventListener("submit", function () {
      submitting = true;
      if (saveTimer) clearTimeout(saveTimer);
      if (retryTimer) clearTimeout(retryTimer);
    });
    var leave = form.querySelector("[data-leave-confirm]");
    if (leave) {
      leave.addEventListener("click", function (ev) {
        if (!window.confirm("Keluar dari pengerjaan? Jawaban yang sudah dipilih tersimpan otomatis dan percobaan tetap berjalan sampai batas waktu.")) {
          ev.preventDefault();
        } else {
          flushAutosave();
          submitting = true;
        }
      });
    }
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "hidden") flushAutosave();
    });
    window.addEventListener("pagehide", flushAutosave);
    window.addEventListener("beforeunload", function (ev) {
      // Flush first; warn only when answers are still unsaved after
      // that (e.g. no sendBeacon/fetch), so a warning on every leave
      // does not train users to ignore it.
      flushAutosave();
      if (!submitting && isDirty()) {
        ev.preventDefault();
        ev.returnValue = "";
      }
    });
  }

  function formatRemaining(ms) {
    if (ms <= 0) return "Waktu habis";
    var totalSec = Math.floor(ms / 1000);
    var mins = Math.floor(totalSec / 60);
    var secs = totalSec % 60;
    return String(mins).padStart(2, "0") + ":" + String(secs).padStart(2, "0");
  }

  // Count down on the server's clock: a device clock that runs fast would
  // otherwise auto-submit early, and a slow one would promise time the server
  // will not grant. The offset is measured once, when the page loads.
  var clockOffset = 0;
  nodes.forEach(function (el) {
    var serverNow = Date.parse(el.getAttribute("data-server-now") || "");
    if (!Number.isNaN(serverNow)) clockOffset = serverNow - Date.now();
  });

  var autoSubmitted = false;
  function tick() {
    var now = Date.now() + clockOffset;
    var expired = false;
    nodes.forEach(function (el) {
      var target = Date.parse(el.getAttribute("data-expires-at") || "");
      if (Number.isNaN(target)) return;
      var rem = target - now;
      el.textContent = formatRemaining(rem);
      if (rem <= 0) {
        expired = true;
        el.classList.remove("badge-warning");
        el.classList.add("badge-error");
      }
      // Gentle pulse only in the final five minutes; the CSS animation
      // is neutralised under prefers-reduced-motion.
      el.classList.toggle("inp-timer-low", rem > 0 && rem <= 5 * 60 * 1000);
    });
    if (expired && form && !autoSubmitted && !submitting) {
      // Deadline reached: send whatever is currently selected. The server
      // remains the deadline authority and rejects a genuinely late submit.
      autoSubmitted = true;
      submitting = true;
      setStatus("Waktu habis. Mengirim jawaban…");
      if (typeof form.requestSubmit === "function") {
        form.requestSubmit();
      } else {
        form.submit();
      }
    }
  }

  tick();
  setInterval(tick, 1000);
})();
