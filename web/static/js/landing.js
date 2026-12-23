(function () {
  // 1. Course showcase: rows are plain links. Pointing at or focusing one
  // shows it in the panel; the filter narrows the list in place.
  var courseItems = Array.prototype.slice.call(document.querySelectorAll("[data-course-item]"));
  var filterTabs = document.querySelectorAll("[data-course-filter]");
  var panel = document.querySelector("[data-course-detail]");

  if (courseItems.length && panel) {
    var panelImg = panel.querySelector("[data-detail-img]");

    var previewCourse = function (item) {
      if (item.classList.contains("is-active")) return;
      courseItems.forEach(function (row) {
        row.classList.toggle("is-active", row === item);
      });
      panel.setAttribute("href", item.getAttribute("href"));
      ["title", "meta", "summary", "instructor"].forEach(function (key) {
        panel.querySelector("[data-detail-" + key + "]").textContent = item.getAttribute("data-" + key) || "";
      });
      panelImg.srcset = item.getAttribute("data-image-srcset") || "";
      panelImg.src = item.getAttribute("data-image") || "";
    };

    courseItems.forEach(function (item) {
      item.addEventListener("pointerenter", function () { previewCourse(item); });
      item.addEventListener("focus", function () { previewCourse(item); });
    });

    filterTabs.forEach(function (tab) {
      tab.addEventListener("click", function (e) {
        // Without JS these links open the filtered catalog instead.
        e.preventDefault();
        var filter = tab.getAttribute("data-course-filter");
        filterTabs.forEach(function (t) {
          if (t === tab) t.setAttribute("aria-current", "true");
          else t.removeAttribute("aria-current");
        });
        var visible = courseItems.filter(function (item) {
          var row = item.closest("[data-course-row]");
          var show = filter === "all" || row.getAttribute("data-access") === filter;
          row.classList.toggle("hidden", !show);
          return show;
        });
        if (visible.length) previewCourse(visible[0]);
      });
    });
  }

  // 2. Case Study Interactive Practice (#latihan)
  var cases = [
    {
      title: "Tenggat dalam ringkasan rapat",
      desc: "Anda memakai AI untuk merangkum rapat tim. Ringkasan itu menyebut laporan harus dikirim hari Jumat, padahal catatan rapat tidak mencantumkan tenggat.",
      syllabusHref: "/courses?q=AI",
      question: "Apa yang Anda lakukan sebelum membagikan ringkasan?",
      options: [
        "Gunakan tanggal dari rapat sebelumnya",
        "Tandai tenggat untuk dikonfirmasi",
        "Kirim ringkasan tanpa mengubahnya"
      ],
      correctIndex: 1,
      explanationCorrect: "Tepat. AI dapat menyisipkan detail yang tidak ada di catatan sumber. Tandai bagian yang belum terkonfirmasi sebelum dibagikan ke tim.",
      explanationWrong: "Kurang tepat. Mengisi atau mengirim tanggal yang belum terverifikasi berisiko memicu kekeliruan jadwal kerja tim. Pilihan terbaik adalah menandai tenggat untuk dikonfirmasi."
    },
    {
      title: "Jumlah peserta tidak mencerminkan hasil",
      desc: "Laporan bulanan mitra menunjukkan 120 orang menghadiri pelatihan lapangan, tetapi tidak menjelaskan apakah peserta benar-benar menerapkan prosedur baru di lokasi.",
      syllabusHref: "/courses",
      question: "Tindakan evaluasi mana yang paling tepat ditambahkan?",
      options: [
        "Gunakan daftar hadir saja sebagai indikator dampak akhir",
        "Tambahkan indikator perubahan praktik dan verifikasi lapangan",
        "Kurangi frekuensi pelaporan agar angka tampak lebih stabil"
      ],
      correctIndex: 1,
      explanationCorrect: "Tepat. Daftar hadir hanya mengukur keluaran (output). Evaluasi MEAL memerlukan indikator capaian dan verifikasi perubahan perilaku di lapangan.",
      explanationWrong: "Kurang tepat. Daftar hadir baru mengukur keterlibatan awal. Tambahkan indikator penerapan praktik dan verifikasi lapangan agar evaluasi bermakna."
    },
    {
      title: "Deviasi anggaran pos logistik",
      desc: "Pada pertengahan kuartal, realisasi biaya logistik proyek mencapai 22% di atas rencana bulanan tanpa catatan persetujuan perubahan ruang lingkup.",
      syllabusHref: "/courses?q=Keuangan",
      question: "Langkah pertama apa yang harus diambil pemimpin tim?",
      options: [
        "Menunda pencatatan hingga penutupan tahun buku",
        "Memverifikasi bukti transaksi dan meninjau ulang deviasi bersama tim keuangan",
        "Memindahkan selisih biaya ke pos pelatihan tanpa persetujuan"
      ],
      correctIndex: 1,
      explanationCorrect: "Tepat. Pemeriksaan dokumen sumber dan tinjauan deviasi bersama tim keuangan menjaga akuntabilitas serta mencegah pembengkakan anggaran berlanjut.",
      explanationWrong: "Kurang tepat. Penundaan atau pengalihan pos tanpa otorisasi menyembunyikan risiko biaya. Lakukan verifikasi bukti transaksi dan tinjau deviasi bersama tim keuangan."
    }
  ];

  var caseTabs = document.querySelectorAll("[data-case-tab]");
  var caseImg = document.querySelector("[data-case-img]");
  var caseTitle = document.querySelector("[data-case-title]");
  var caseDesc = document.querySelector("[data-case-desc]");
  var caseSyllabus = document.querySelector("[data-case-syllabus]");
  var caseQuestion = document.querySelector("[data-case-question]");
  var caseOptionsWrap = document.querySelector("[data-case-options]");
  var caseFeedback = document.querySelector("[data-case-feedback]");
  var caseSubmit = document.querySelector("[data-case-submit]");
  var caseNext = document.querySelector("[data-case-next]");
  var caseProgressText = document.querySelector("[data-case-progress-text]");

  if (caseOptionsWrap && caseSubmit && caseNext) {
    var activeCaseIdx = 0;
    var selectedAnswers = [null, null, null];
    // The answer that was last checked per case; null means not tried yet.
    var checkedAnswers = [null, null, null];
    // Versioned, responsive URLs rendered by the server into data attributes.
    var images = caseImg.getAttribute("data-case-images").split("|");
    var srcsets = caseImg.getAttribute("data-case-srcsets").split("|");

    var nextUntried = function () {
      for (var step = 1; step < cases.length; step++) {
        var i = (activeCaseIdx + step) % cases.length;
        if (checkedAnswers[i] === null) return i;
      }
      return -1;
    };

    // Everything that depends on the picked and checked answers.
    var updateState = function () {
      var picked = selectedAnswers[activeCaseIdx];
      var checked = checkedAnswers[activeCaseIdx];
      var item = cases[activeCaseIdx];
      var judged = checked !== null && checked === picked;
      var right = judged && picked === item.correctIndex;

      caseOptionsWrap.querySelectorAll("label").forEach(function (label, i) {
        label.classList.toggle("is-picked", i === picked);
        label.classList.toggle("is-right", i === picked && right);
        label.classList.toggle("is-wrong", i === picked && judged && !right);
      });
      caseFeedback.classList.toggle("hidden", !judged);
      caseFeedback.classList.toggle("is-right", right);
      caseFeedback.classList.toggle("is-wrong", judged && !right);
      caseFeedback.textContent = judged ? (right ? item.explanationCorrect : item.explanationWrong) : "";
      caseSubmit.disabled = picked === null;
      caseSubmit.classList.toggle("hidden", judged);
      caseNext.classList.toggle("hidden", !judged || nextUntried() < 0);

      caseTabs.forEach(function (tab, i) {
        tab.setAttribute("aria-pressed", i === activeCaseIdx ? "true" : "false");
        tab.querySelector("[data-case-state]").textContent =
          checkedAnswers[i] !== null ? "Selesai" : i === activeCaseIdx ? "Sedang dibuka" : "Belum dicoba";
      });
      var done = checkedAnswers.filter(function (a) { return a !== null; }).length;
      caseProgressText.textContent = done + " dari " + cases.length + " kasus selesai";
    };

    var renderCase = function (idx) {
      activeCaseIdx = idx;
      var item = cases[idx];
      caseImg.srcset = srcsets[idx];
      caseImg.src = images[idx];
      caseTitle.textContent = item.title;
      caseDesc.textContent = item.desc;
      caseSyllabus.setAttribute("href", item.syllabusHref);
      caseQuestion.textContent = item.question;

      caseOptionsWrap.textContent = "";
      item.options.forEach(function (optText, optIdx) {
        var label = document.createElement("label");
        label.className = "inp-case-option";
        var input = document.createElement("input");
        input.type = "radio";
        input.name = "case_choice";
        input.value = String(optIdx);
        input.className = "radio radio-primary";
        input.checked = selectedAnswers[idx] === optIdx;
        var span = document.createElement("span");
        span.textContent = optText;
        label.appendChild(input);
        label.appendChild(span);
        caseOptionsWrap.appendChild(label);
      });
      updateState();
    };

    caseOptionsWrap.addEventListener("change", function (e) {
      selectedAnswers[activeCaseIdx] = Number(e.target.value);
      updateState();
    });
    caseSubmit.addEventListener("click", function () {
      checkedAnswers[activeCaseIdx] = selectedAnswers[activeCaseIdx];
      updateState();
      // The pressed button is gone now; keep keyboard users in place.
      caseFeedback.focus({ preventScroll: true });
    });
    caseNext.addEventListener("click", function () {
      var idx = nextUntried();
      if (idx < 0) return;
      renderCase(idx);
      caseQuestion.focus({ preventScroll: true });
    });
    caseTabs.forEach(function (tab) {
      tab.addEventListener("click", function () {
        renderCase(Number(tab.getAttribute("data-case-tab")));
      });
    });

    renderCase(0);
  }

  // 3. The learning steps, the verify form, and the FAQ need no JS.
})();
