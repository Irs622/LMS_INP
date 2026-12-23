(function () {
  // Case study practice (#latihan): picking an answer explains it at once.
  var cases = [
    {
      question: "Ringkasan rapat dari AI memuat tenggat yang tidak ada di catatan. Apa langkah Anda?",
      options: ["Pakai tanggal rapat sebelumnya", "Konfirmasi tenggatnya dulu", "Kirim apa adanya"],
      correctIndex: 1,
      explanation: "AI bisa menambahkan detail yang tidak ada di sumber, jadi konfirmasi dulu."
    },
    {
      question: "Laporan mencatat 120 peserta hadir. Apa yang perlu ditambahkan untuk menilai hasilnya?",
      options: ["Bukti perubahan praktik di lapangan", "Daftar hadir yang lebih rinci", "Tidak ada, angkanya sudah cukup"],
      correctIndex: 0,
      explanation: "Kehadiran belum menunjukkan perubahan, jadi periksa praktiknya di lapangan."
    },
    {
      question: "Biaya logistik 22% di atas rencana tanpa persetujuan. Apa langkah pertama?",
      options: ["Tunda pencatatannya", "Pindahkan selisih ke pos lain", "Periksa bukti transaksi bersama tim keuangan"],
      correctIndex: 2,
      explanation: "Menunda atau memindahkan selisih menutupi masalah, jadi periksa buktinya dulu."
    }
  ];

  var caseCount = document.querySelector("[data-case-count]");
  var caseQuestion = document.querySelector("[data-case-question]");
  var caseOptions = document.querySelectorAll("[data-case-options] button");
  var caseFeedback = document.querySelector("[data-case-feedback]");
  var caseNext = document.querySelector("[data-case-next]");
  var caseDone = document.querySelector("[data-case-done]");

  if (caseCount && caseQuestion && caseOptions.length && caseFeedback && caseNext && caseDone) {
    var activeCase = 0;

    var renderCase = function (picked) {
      var item = cases[activeCase];
      var answered = picked !== null;
      caseCount.textContent = "Soal " + (activeCase + 1) + " dari " + cases.length;
      caseQuestion.textContent = item.question;
      caseOptions.forEach(function (button, i) {
        button.querySelector("[data-case-label]").textContent = item.options[i];
        button.setAttribute("aria-pressed", i === picked ? "true" : "false");
        // A wrong pick also shows which answer was right.
        button.classList.toggle("is-right", answered && i === item.correctIndex);
        button.classList.toggle("is-wrong", i === picked && i !== item.correctIndex);
      });
      caseFeedback.textContent = answered
        ? (picked === item.correctIndex ? "Tepat. " : "Kurang tepat, jawabannya " + "ABC".charAt(item.correctIndex) + ". ") + item.explanation
        : "";
      var last = activeCase === cases.length - 1;
      caseNext.classList.toggle("hidden", !answered || last);
      caseDone.classList.toggle("hidden", !answered || !last);
    };

    caseOptions.forEach(function (button, i) {
      button.addEventListener("click", function () { renderCase(i); });
    });
    caseNext.addEventListener("click", function () {
      activeCase += 1;
      renderCase(null);
      // The pressed button is gone now; keep keyboard users in place.
      caseQuestion.focus({ preventScroll: true });
    });

    renderCase(null);
  }
})();
