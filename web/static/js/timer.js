(function () {
  var nodes = document.querySelectorAll("[data-expires-at]");
  if (!nodes.length) return;

  function formatRemaining(ms) {
    if (ms <= 0) return "Waktu habis";
    var totalSec = Math.floor(ms / 1000);
    var mins = Math.floor(totalSec / 60);
    var secs = totalSec % 60;
    return String(mins).padStart(2, "0") + ":" + String(secs).padStart(2, "0");
  }

  function tick() {
    var now = Date.now();
    nodes.forEach(function (el) {
      var target = Date.parse(el.getAttribute("data-expires-at") || "");
      if (Number.isNaN(target)) return;
      var rem = target - now;
      el.textContent = formatRemaining(rem);
      if (rem <= 0) {
        el.classList.remove("badge-warning");
        el.classList.add("badge-error");
      }
    });
  }

  tick();
  setInterval(tick, 1000);
})();
