(function () {
  var nodes = document.querySelectorAll("[data-expires-at]");
  var form = document.querySelector("[data-attempt-form]");
  if (!nodes.length && !form) return;

  var submitting = false;
  var dirty = false;
  var saveTimer = null;
  var statusEl = form ? form.querySelector("[data-autosave-status]") : null;

  function setStatus(text) {
    if (statusEl) statusEl.textContent = text;
  }

  function autosave() {
    if (!form || submitting || !dirty) return;
    var url = form.getAttribute("data-autosave-url");
    if (!url || typeof fetch !== "function") return;
    dirty = false;
    setStatus("Menyimpan jawaban…");
    fetch(url, {
      method: "POST",
      body: new FormData(form),
      credentials: "same-origin",
      headers: { "X-Requested-With": "fetch" }
    }).then(function (res) {
      if (res.ok) {
        setStatus("Jawaban tersimpan otomatis.");
      } else if (res.status === 410) {
        setStatus("Waktu pengerjaan telah habis.");
      } else {
        dirty = true;
        setStatus("Gagal menyimpan otomatis. Periksa koneksi Anda.");
      }
    }).catch(function () {
      dirty = true;
      setStatus("Gagal menyimpan otomatis. Periksa koneksi Anda.");
    });
  }

  function scheduleAutosave() {
    dirty = true;
    setStatus("Jawaban belum tersimpan…");
    if (saveTimer) clearTimeout(saveTimer);
    saveTimer = setTimeout(autosave, 800);
  }

  if (form) {
    form.addEventListener("change", scheduleAutosave);
    setInterval(autosave, 15000);
    form.addEventListener("submit", function () {
      submitting = true;
    });
    var leave = form.querySelector("[data-leave-confirm]");
    if (leave) {
      leave.addEventListener("click", function (ev) {
        if (!window.confirm("Keluar dari pengerjaan? Jawaban yang sudah dipilih tersimpan otomatis dan percobaan tetap berjalan sampai batas waktu.")) {
          ev.preventDefault();
        } else {
          submitting = true;
        }
      });
    }
    window.addEventListener("beforeunload", function (ev) {
      // Warn only when there are unsaved changes: answers already
      // autosaved (or never touched) leave nothing to lose, and a
      // warning on every leave trains users to ignore it.
      if (!submitting && dirty) {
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

  var autoSubmitted = false;
  function tick() {
    var now = Date.now();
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
