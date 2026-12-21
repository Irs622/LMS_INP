(function () {
  // 1. Course Showcase: Filter Tabs, Sort, and Master-Detail Switching
  var filterTabs = document.querySelectorAll("[data-course-filter]");
  var sortSelect = document.querySelector("[data-course-sort]");
  var courseList = document.querySelector("[data-course-list]");
  var courseCountEl = document.querySelector("[data-course-count]");
  var courseSeatsTotalEl = document.querySelector("[data-course-seats-total]");

  var detailPanel = document.querySelector("[data-course-detail]");
  var detailImg = document.querySelector("[data-detail-img]");
  var detailCategory = document.querySelector("[data-detail-category]");
  var detailAccess = document.querySelector("[data-detail-access]");
  var detailDuration = document.querySelector("[data-detail-duration]");
  var detailSeats = document.querySelector("[data-detail-seats]");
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
        row.classList.toggle("bg-inp-sky-100", isTarget);
        row.classList.toggle("border-l-inp-blue", isTarget);
        row.classList.toggle("bg-white", !isTarget);
        row.classList.toggle("hover:bg-inp-sky-50", !isTarget);
        row.classList.toggle("border-l-transparent", !isTarget);
        var titleSpan = row.querySelector("[data-row-title]");
        if (titleSpan) {
          titleSpan.classList.toggle("text-inp-blue-dark", isTarget);
          titleSpan.classList.toggle("text-inp-ink", !isTarget);
          titleSpan.classList.toggle("group-hover:text-inp-blue", !isTarget);
        }
        var chevron = row.querySelector("[data-row-chevron]");
        if (chevron) {
          chevron.classList.toggle("text-inp-blue", isTarget);
          chevron.classList.toggle("translate-x-0.5", isTarget);
          chevron.classList.toggle("text-inp-muted/70", !isTarget);
          chevron.classList.toggle("group-hover:text-inp-blue", !isTarget);
        }
      });

      function updateDetail() {
        var title = item.getAttribute("data-title") || "";
        if (detailImg) {
          detailImg.src = item.getAttribute("data-image") || "";
          detailImg.srcset = item.getAttribute("data-image-srcset") || "";
          detailImg.alt = "Pratinjau kursus " + title;
          detailImg.classList.add("inp-loaded");
        }
        if (detailCategory) detailCategory.textContent = item.getAttribute("data-category") || "";
        if (detailAccess) detailAccess.textContent = item.getAttribute("data-access-label") || "";
        if (detailDuration) {
          detailDuration.textContent =
            item.getAttribute("data-duration-label") ||
            (item.getAttribute("data-duration") || "0") + " jam";
        }
        if (detailSeats) detailSeats.textContent = item.getAttribute("data-seat-label") || "";
        if (detailTitle) detailTitle.textContent = title;
        if (detailSummary) detailSummary.textContent = item.getAttribute("data-summary") || "";
        if (detailInstructor) detailInstructor.textContent = item.getAttribute("data-instructor") || "";
        if (detailCta) detailCta.setAttribute("href", item.getAttribute("data-cta") || "/courses");
      }

      var reduceMotion =
        window.matchMedia &&
        window.matchMedia("(prefers-reduced-motion: reduce)").matches;
      if (detailPanel && !reduceMotion) {
        detailPanel.classList.add("opacity-60");
        updateDetail();
        window.requestAnimationFrame(function () {
          detailPanel.classList.remove("opacity-60");
        });
      } else {
        updateDetail();
      }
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
        courseCountEl.textContent = "Menampilkan " + visibleRows.length + " kursus";
      }
      if (courseSeatsTotalEl) {
        if (hasSeatCap) {
          courseSeatsTotalEl.textContent = seatsSum + " kursi tersisa";
          courseSeatsTotalEl.classList.remove("hidden");
        } else {
          courseSeatsTotalEl.classList.add("hidden");
        }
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
      tab.addEventListener("click", function (e) {
        // Tabs are links to the filtered catalog for no-JS; with JS
        // they filter the showcase in place instead.
        e.preventDefault();
        activeFilter = tab.getAttribute("data-course-filter") || "all";
        filterTabs.forEach(function (t) {
          var active = t === tab;
          // Filter tabs are links (no-JS fallback), so aria-current --
          // not aria-pressed, which is invalid on <a> -- marks the active one.
          if (active) {
            t.setAttribute("aria-current", "true");
          } else {
            t.removeAttribute("aria-current");
          }
          t.classList.toggle("border-inp-blue", active);
          t.classList.toggle("text-inp-blue", active);
          t.classList.toggle("border-transparent", !active);
          t.classList.toggle("text-inp-muted", !active);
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
        bar.classList.toggle("bg-inp-sky", filled);
        bar.classList.toggle("bg-white/25", !filled);
      });
    }

    function setSubmitEnabled(enabled) {
      caseSubmit.disabled = !enabled;
      caseSubmit.classList.toggle("bg-inp-blue", enabled);
      caseSubmit.classList.toggle("hover:bg-inp-blue-dark", enabled);
      caseSubmit.classList.toggle("text-white", enabled);
      caseSubmit.classList.toggle("bg-inp-canvas", !enabled);
      caseSubmit.classList.toggle("text-inp-muted", !enabled);
    }

    function showFeedback(isCorrect, text) {
      if (!caseFeedback) return;
      caseFeedback.textContent = text;
      caseFeedback.classList.remove(
        "hidden",
        "bg-inp-success-bg",
        "border-inp-success-border",
        "text-inp-success",
        "bg-inp-gold-bg",
        "border-inp-gold-soft",
        "text-inp-gold-dark"
      );
      if (isCorrect) {
        caseFeedback.classList.add("bg-inp-success-bg", "border-inp-success-border", "text-inp-success");
      } else {
        caseFeedback.classList.add("bg-inp-gold-bg", "border-inp-gold-soft", "text-inp-gold-dark");
      }
    }

    function renderCase(idx) {
      activeCaseIdx = idx;
      var item = cases[idx];
      caseTabs.forEach(function (tab, i) {
        var active = i === idx;
        tab.setAttribute("aria-pressed", active ? "true" : "false");
        tab.classList.toggle("border-inp-sky", active);
        tab.classList.toggle("text-inp-sky", active);
        tab.classList.toggle("border-transparent", !active);
        tab.classList.toggle("text-inp-sky-100", !active);
      });

      if (caseImg) {
        // Versioned, responsive URLs rendered by the server into data
        // attributes: hardcoding /static/img/*.jpg here would download
        // the full-size original a second time under an unversioned URL.
        var images = (caseImg.getAttribute("data-case-images") || "").split("|");
        var srcsets = (caseImg.getAttribute("data-case-srcsets") || "").split("|");
        if (images[idx]) caseImg.src = images[idx];
        if (srcsets[idx]) caseImg.srcset = srcsets[idx];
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
          "min-h-[48px] px-4 py-3 rounded-lg border flex items-center gap-3 text-sm font-semibold text-inp-ink transition-colors " +
          (isPicked ? "border-inp-blue bg-inp-sky-50" : "border-inp-border-alt hover:border-inp-blue");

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
          lbl.classList.toggle("border-inp-blue", active);
          lbl.classList.toggle("bg-inp-sky-50", active);
          lbl.classList.toggle("border-inp-border-alt", !active);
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

  // 3. Cara belajar steps are native <details> (no JS needed).

  // 4. Certificate Verification Helpers (#verifikasi)
  var sampleDetails = document.getElementById("sample-verify-details");
  var sampleResultBox = document.getElementById("sample-verify-result");
  var sampleQrBtn = document.querySelector("[data-sample-qr-btn]");

  if (sampleQrBtn && sampleDetails && sampleResultBox) {
    sampleQrBtn.addEventListener("click", function () {
      sampleDetails.open = true;
      sampleResultBox.scrollIntoView({
        behavior: window.matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth",
        block: "nearest"
      });
    });
  }

  // 5. FAQ items are native <details> (no JS needed).
})();
