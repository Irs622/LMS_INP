"use strict";

// Try-it-out for the internal API docs: builds the URL from the operation
// card inputs and calls the API with the existing session cookie.
document.querySelectorAll(".op").forEach(function (card) {
  var button = card.querySelector(".try");
  var result = card.querySelector(".result");
  button.addEventListener("click", function () {
    var path = card.getAttribute("data-path");
    var query = new URLSearchParams();
    var missing = "";
    card.querySelectorAll("input[data-param]").forEach(function (input) {
      var name = input.getAttribute("data-param");
      var value = input.value.trim();
      if (input.getAttribute("data-in") === "path") {
        if (!value) { missing = name; }
        path = path.replace("{" + name + "}", encodeURIComponent(value));
      } else if (value) {
        query.set(name, value);
      }
    });
    result.hidden = false;
    if (missing) {
      result.textContent = "Parameter wajib belum diisi: " + missing;
      return;
    }
    var url = path + (query.toString() ? "?" + query.toString() : "");
    result.textContent = "Memuat " + url + " …";
    fetch(url, { headers: { "Accept": "application/json" }, credentials: "same-origin" })
      .then(function (resp) {
        return resp.text().then(function (text) {
          var body = text;
          try { body = JSON.stringify(JSON.parse(text), null, 2); } catch (e) { /* keep raw */ }
          result.textContent = "HTTP " + resp.status + " " + url + "\n\n" + body;
        });
      })
      .catch(function (err) {
        result.textContent = "Gagal memanggil API: " + err.message;
      });
  });
});
