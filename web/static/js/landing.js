(function () {
  // 1. Course Showcase: Filter Tabs, Sort, and Master-Detail Switching
  var filterTabs = document.querySelectorAll("[data-course-filter]");
  var sortSelect = document.querySelector("[data-course-sort]");
  var courseList = document.querySelector("[data-course-list]");
  var courseCountEl = document.querySelector("[data-course-count]");
  var courseSeatsTotalEl = document.querySelector("[data-course-seats-total]");

  var detailImg = document.querySelector("[data-detail-img]");
  var detailCategory = document.querySelector("[data-detail-category]");
  var detailDuration = document.querySelector("[data-detail-duration]");
  var detailTitle = document.querySelector("[data-detail-title]");
  var detailSummary = document.querySelector("[data-detail-summary]");
  var detailInstructor = document.querySelector("[data-detail-instructor]");
  var detailCta = document.querySelector("[data-detail-cta]");

  if (courseList) {
    var activeFilter = "all";
    var courseItems = Array.prototype.slice.call(
      courseList.querySelectorAll("[data-course-item]")
    );

    function selectCourseRow(item) {
      if (!item) return;
      courseItems.forEach(function (row) {
        var isTarget = row === item;
        row.setAttribute("aria-pressed", isTarget ? "true" : "false");
        row.classList.toggle("bg-[#DFF1FE]", isTarget);
        row.classList.toggle("border-l-[#095CC3]", isTarget);
        row.classList.toggle("bg-white", !isTarget);
        row.classList.toggle("hover:bg-[#EFF9FF]", !isTarget);
        row.classList.toggle("border-l-transparent", !isTarget);
        var titleSpan = row.querySelector("[data-row-title]");
        if (titleSpan) {
          titleSpan.classList.toggle("text-[#064F95]", isTarget);
          titleSpan.classList.toggle("text-[#0C2949]", !isTarget);
        }
      });

      var title = item.getAttribute("data-title") || "";
      if (detailImg) {
        detailImg.src = item.getAttribute("data-image") || "";
        detailImg.alt = "Pratinjau kursus " + title;
      }
      if (detailCategory) detailCategory.textContent = item.getAttribute("data-category") || "";
      if (detailDuration) {
        detailDuration.textContent =
          item.getAttribute("data-duration-label") ||
          (item.getAttribute("data-duration") || "0") + " jam";
      }
      if (detailTitle) detailTitle.textContent = title;
      if (detailSummary) detailSummary.textContent = item.getAttribute("data-summary") || "";
      if (detailInstructor) detailInstructor.textContent = item.getAttribute("data-instructor") || "";
      if (detailCta) detailCta.setAttribute("href", item.getAttribute("data-cta") || "/courses");
    }

    function applyFilterAndSort() {
      var sortKey = sortSelect ? sortSelect.value : "recommended";
      var sorted = courseItems.slice().sort(function (a, b) {
        if (sortKey === "duration-asc") {
          return Number(a.getAttribute("data-duration")) - Number(b.getAttribute("data-duration"));
        }
        if (sortKey === "seats-desc") {
          return Number(b.getAttribute("data-seats")) - Number(a.getAttribute("data-seats"));
        }
        return Number(a.getAttribute("data-order")) - Number(b.getAttribute("data-order"));
      });

      var visibleRows = [];
      var seatsSum = 0;
      var hasSeatCap = false;

      sorted.forEach(function (row) {
        courseList.appendChild(row);
        var access = row.getAttribute("data-access");
        var visible = activeFilter === "all" || access === activeFilter;
        row.classList.toggle("hidden", !visible);
        if (visible) {
          visibleRows.push(row);
          if (row.getAttribute("data-has-seat-cap") === "true") {
            hasSeatCap = true;
            seatsSum += Number(row.getAttribute("data-seats") || 0);
          }
        }
      });

      if (courseCountEl) {
        courseCountEl.textContent = visibleRows.length + " kursus";
      }
      if (courseSeatsTotalEl) {
        courseSeatsTotalEl.textContent = hasSeatCap
          ? seatsSum + " kursi tersisa"
          : visibleRows.length + " kursus tersedia";
      }

      var currentSelected = visibleRows.find(function (row) {
        return row.getAttribute("aria-pressed") === "true";
      });
      if (!currentSelected && visibleRows.length > 0) {
        selectCourseRow(visibleRows[0]);
      }
    }

    courseItems.forEach(function (row) {
      row.addEventListener("click", function () {
        selectCourseRow(row);
      });
    });

    filterTabs.forEach(function (tab) {
      tab.addEventListener("click", function () {
        activeFilter = tab.getAttribute("data-course-filter") || "all";
        filterTabs.forEach(function (t) {
          var active = t === tab;
          t.setAttribute("aria-selected", active ? "true" : "false");
          t.classList.toggle("border-[#095CC3]", active);
          t.classList.toggle("text-[#095CC3]", active);
          t.classList.toggle("border-transparent", !active);
          t.classList.toggle("text-[#506981]", !active);
        });
        applyFilterAndSort();
      });
    });

    if (sortSelect) {
      sortSelect.addEventListener("change", applyFilterAndSort);
    }
  }

  // 2. Case Study Interactive Practice (#latihan)
  var cases = [
    {
      image: "/static/img/course-ai.jpg",
      imageAlt: "Ilustrasi studi kasus AI",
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
      image: "/static/img/course-meal.jpg",
      imageAlt: "Ilustrasi studi kasus Evaluasi program",
      title: "Jumlah peserta tidak mencerminkan hasil",
      desc: "Laporan bulanan mitra menunjukkan 120 orang menghadiri pelatihan lapangan, tetapi tidak menjelaskan apakah peserta benar-benar menerapkan prosedur baru di lokasi.",
      syllabusHref: "/courses?q=MEAL",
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
      image: "/static/img/course-finance.jpg",
      imageAlt: "Ilustrasi studi kasus Keuangan",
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
  var caseProgressText = document.querySelector("[data-case-progress-text]");
  var caseBars = document.querySelectorAll("[data-case-bar]");

  if (caseOptionsWrap && caseSubmit) {
    var activeCaseIdx = 0;
    var selectedAnswers = [null, null, null];
    var completedCases = [false, false, false];

    function updateProgress() {
      var done = completedCases.filter(Boolean).length;
      if (caseProgressText) {
        caseProgressText.textContent = done + " dari " + cases.length + " kasus selesai";
      }
      caseBars.forEach(function (bar, i) {
        var filled = Boolean(completedCases[i]);
        bar.classList.toggle("bg-[#84CFFF]", filled);
        bar.classList.toggle("bg-white/25", !filled);
      });
    }

    function setSubmitEnabled(enabled) {
      caseSubmit.disabled = !enabled;
      caseSubmit.classList.toggle("bg-[#095CC3]", enabled);
      caseSubmit.classList.toggle("hover:bg-[#064F95]", enabled);
      caseSubmit.classList.toggle("text-white", enabled);
      caseSubmit.classList.toggle("bg-[#F0F4F9]", !enabled);
      caseSubmit.classList.toggle("text-[#506981]", !enabled);
    }

    function showFeedback(isCorrect, text) {
      if (!caseFeedback) return;
      caseFeedback.textContent = text;
      caseFeedback.classList.remove(
        "hidden",
        "bg-[#ECFDF3]",
        "border-[#BBF7D0]",
        "text-[#14532D]",
        "bg-[#FDF6E3]",
        "border-[#E4D1B2]",
        "text-[#7A5205]"
      );
      if (isCorrect) {
        caseFeedback.classList.add("bg-[#ECFDF3]", "border-[#BBF7D0]", "text-[#14532D]");
      } else {
        caseFeedback.classList.add("bg-[#FDF6E3]", "border-[#E4D1B2]", "text-[#7A5205]");
      }
    }

    function renderCase(idx) {
      activeCaseIdx = idx;
      var item = cases[idx];
      caseTabs.forEach(function (tab, i) {
        var active = i === idx;
        tab.setAttribute("aria-selected", active ? "true" : "false");
        tab.classList.toggle("border-[#84CFFF]", active);
        tab.classList.toggle("text-[#84CFFF]", active);
        tab.classList.toggle("border-transparent", !active);
        tab.classList.toggle("text-[#DFF1FE]", !active);
      });

      if (caseImg) {
        caseImg.src = item.image;
        caseImg.alt = item.imageAlt;
      }
      if (caseTitle) caseTitle.textContent = item.title;
      if (caseDesc) caseDesc.textContent = item.desc;
      if (caseSyllabus) caseSyllabus.setAttribute("href", item.syllabusHref);
      if (caseQuestion) caseQuestion.textContent = item.question;

      caseOptionsWrap.innerHTML = "";
      item.options.forEach(function (optText, optIdx) {
        var label = document.createElement("label");
        var isPicked = selectedAnswers[idx] === optIdx;
        label.className =
          "min-h-[48px] px-4 py-3 rounded-lg border flex items-center gap-3 text-sm font-semibold text-[#0C2949] transition-colors " +
          (isPicked ? "border-[#095CC3] bg-[#EFF9FF]" : "border-[#CAD5E2] hover:border-[#095CC3]");

        var input = document.createElement("input");
        input.type = "radio";
        input.name = "case_choice";
        input.value = String(optIdx);
        input.className = "radio radio-primary radio-sm";
        input.checked = isPicked;

        var span = document.createElement("span");
        span.textContent = optText;

        label.appendChild(input);
        label.appendChild(span);
        caseOptionsWrap.appendChild(label);
      });

      if (caseFeedback) {
        if (completedCases[idx] && selectedAnswers[idx] !== null) {
          var correct = selectedAnswers[idx] === item.correctIndex;
          showFeedback(correct, correct ? item.explanationCorrect : item.explanationWrong);
        } else {
          caseFeedback.classList.add("hidden");
          caseFeedback.textContent = "";
        }
      }

      setSubmitEnabled(selectedAnswers[idx] !== null);
    }

    caseOptionsWrap.addEventListener("change", function (e) {
      if (e.target && e.target.name === "case_choice") {
        selectedAnswers[activeCaseIdx] = Number(e.target.value);
        setSubmitEnabled(true);
        var labels = caseOptionsWrap.querySelectorAll("label");
        labels.forEach(function (lbl, i) {
          var active = i === selectedAnswers[activeCaseIdx];
          lbl.classList.toggle("border-[#095CC3]", active);
          lbl.classList.toggle("bg-[#EFF9FF]", active);
          lbl.classList.toggle("border-[#CAD5E2]", !active);
        });
      }
    });

    caseSubmit.addEventListener("click", function () {
      var chosen = selectedAnswers[activeCaseIdx];
      if (chosen === null) return;
      var item = cases[activeCaseIdx];
      var isCorrect = chosen === item.correctIndex;
      completedCases[activeCaseIdx] = true;
      updateProgress();
      showFeedback(isCorrect, isCorrect ? item.explanationCorrect : item.explanationWrong);
    });

    caseTabs.forEach(function (tab) {
      tab.addEventListener("click", function () {
        var idx = Number(tab.getAttribute("data-case-tab") || 0);
        renderCase(idx);
      });
    });

    renderCase(0);
    updateProgress();
  }

  // 3. Cara belajar 4-Step Accordion (#cara-belajar)
  var stepItems = document.querySelectorAll("[data-step-item]");
  if (stepItems.length > 0) {
    stepItems.forEach(function (item) {
      var trigger = item.querySelector("[data-step-trigger]");
      if (!trigger) return;
      trigger.addEventListener("click", function () {
        var wasOpen = trigger.getAttribute("aria-expanded") === "true";
        stepItems.forEach(function (other) {
          var t = other.querySelector("[data-step-trigger]");
          var p = other.querySelector("[data-step-panel]");
          var badge = other.querySelector("[data-step-badge]");
          var chev = other.querySelector("[data-step-chevron]");
          var open = other === item ? !wasOpen : false;
          if (t) t.setAttribute("aria-expanded", open ? "true" : "false");
          if (p) p.classList.toggle("hidden", !open);
          if (chev) chev.classList.toggle("rotate-180", open);
          if (badge) {
            badge.classList.toggle("bg-[#095CC3]", open);
            badge.classList.toggle("border-[#095CC3]", open);
            badge.classList.toggle("text-white", open);
            badge.classList.toggle("bg-[#DFF1FE]", !open);
            badge.classList.toggle("border-[#095CC3]/40", !open);
            badge.classList.toggle("text-[#064F95]", !open);
          }
        });
      });
    });
  }

  // 4. Certificate Verification Helpers (#verifikasi)
  var tokenInput = document.getElementById("landing-verify-token");
  var fillBtn = document.querySelector("[data-fill-sample-code]");
  var toggleSampleBtn = document.querySelector("[data-toggle-sample-result]");
  var sampleResultBox = document.getElementById("sample-verify-result");
  var sampleChevron = document.querySelector("[data-sample-chevron]");
  var sampleQrBtn = document.querySelector("[data-sample-qr-btn]");

  function setSampleVisible(show) {
    if (!sampleResultBox || !toggleSampleBtn) return;
    sampleResultBox.classList.toggle("hidden", !show);
    toggleSampleBtn.setAttribute("aria-expanded", show ? "true" : "false");
    if (sampleChevron) {
      sampleChevron.classList.toggle("rotate-180", show);
    }
  }

  if (fillBtn && tokenInput) {
    fillBtn.addEventListener("click", function () {
      tokenInput.value = fillBtn.getAttribute("data-fill-sample-code") || "INP-AI-00014";
      tokenInput.focus();
    });
  }

  if (toggleSampleBtn && sampleResultBox) {
    toggleSampleBtn.addEventListener("click", function () {
      setSampleVisible(sampleResultBox.classList.contains("hidden"));
    });
  }

  if (sampleQrBtn && sampleResultBox) {
    sampleQrBtn.addEventListener("click", function () {
      if (tokenInput) {
        tokenInput.value = "INP-AI-00014";
      }
      setSampleVisible(true);
      sampleResultBox.scrollIntoView({
        behavior: window.matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth",
        block: "nearest"
      });
    });
  }

  // 5. FAQ Accordion
  var faqItems = document.querySelectorAll("[data-faq-item]");
  faqItems.forEach(function (item) {
    var trigger = item.querySelector("[data-faq-trigger]");
    var panel = item.querySelector("[data-faq-panel]");
    var chevron = item.querySelector("[data-faq-chevron]");
    if (!trigger || !panel) return;
    trigger.addEventListener("click", function () {
      var open = trigger.getAttribute("aria-expanded") !== "true";
      trigger.setAttribute("aria-expanded", open ? "true" : "false");
      panel.classList.toggle("hidden", !open);
      if (chevron) {
        chevron.classList.toggle("rotate-180", open);
      }
    });
  });
})();
