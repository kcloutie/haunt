// Progressive enhancement for the calendar and request form. Without this
// script the date inputs still work; with it you can drag across day cells (or
// drive the grid with arrows and Enter) to pick a range, and the submit button
// locks while htmx is posting.
(function () {
  "use strict";

  // Echo the CSRF token (rendered into <meta name="csrf-token">) on every htmx
  // request. The cookie is HttpOnly, so this listener is the only way scripts
  // learn the value; plain forms use a hidden csrf_token field instead.
  document.body.addEventListener("htmx:configRequest", function (evt) {
    var meta = document.querySelector('meta[name="csrf-token"]');
    if (meta) {
      evt.detail.headers["X-CSRF-Token"] = meta.content;
    }
  });

  // Lock the submit button while a form is in flight so double-clicks cannot
  // create duplicate requests. htmx swaps the form out on success, so the
  // restore only matters for validation errors that re-render it.
  document.body.addEventListener("htmx:beforeRequest", function (evt) {
    var btn = evt.target.querySelector && evt.target.querySelector("button[type=submit]");
    if (btn) {
      btn.disabled = true;
      btn.dataset.label = btn.textContent;
      btn.textContent = "Submitting\u2026";
    }
  });
  document.body.addEventListener("htmx:afterRequest", function (evt) {
    var btn = evt.target.querySelector && evt.target.querySelector("button[type=submit]");
    if (btn) {
      btn.disabled = false;
      btn.textContent = btn.dataset.label || "Submit request";
    }
  });

  // Calendar drag-select. Listeners live on the document so they survive htmx
  // swapping the form (and its inputs) out from under us.
  var DAY = 86400000;

  // "YYYY-MM-DD" <-> epoch days (UTC math, no timezone surprises).
  function toDays(s) { return Date.parse(s + "T00:00:00Z") / DAY; }
  function toKey(d) { return new Date(d * DAY).toISOString().slice(0, 10); }
  function pretty(s, withYear) {
    var opts = { month: "short", day: "numeric" };
    if (withYear) opts.year = "numeric";
    return new Date(s + "T00:00:00").toLocaleDateString(undefined, opts);
  }

  function wrap() { return document.querySelector(".cal-wrap[data-max-span]"); }
  function maxSpan() {
    var w = wrap();
    return (w && parseInt(w.dataset.maxSpan, 10)) || 30;
  }

  var dragging = false, pending = false, anchor = null, lo = null, hi = null;

  // Mirrors the server-rendered fallback text in partials.html (#pick-hint);
  // keep the two in sync.
  var DEFAULT_HINT = "Drag across the calendar or type your dates to pick a range.";

  function paint() {
    var cells = document.querySelectorAll(".cal-cell[data-date]");
    for (var i = 0; i < cells.length; i++) {
      var d = cells[i].dataset.date;
      var on = lo !== null && d >= lo && d <= hi;
      cells[i].classList.toggle("sel", on);
      if (cells[i].hasAttribute("aria-selected")) {
        cells[i].setAttribute("aria-selected", on ? "true" : "false");
      }
    }
  }

  function clearSel() {
    lo = hi = null;
    anchor = null;
    pending = false;
    paint();
    var hint = document.getElementById("pick-hint");
    if (hint) hint.hidden = true;
    var warn = document.getElementById("conflict-warning");
    if (warn) { warn.hidden = true; warn.textContent = ""; }
  }

  // The advisory overlap list rides on #request-form as JSON (data-conflicts)
  // so no extra fetch is needed; it re-renders with every htmx swap, hence the
  // raw-string cache keyed on the attribute value. Canonical YYYY-MM-DD dates
  // compare lexicographically, matching calendar order.
  var conflictsRaw = null, conflictsList = [];

  function conflicts() {
    var el = document.getElementById("request-form");
    var raw = (el && el.dataset.conflicts) || "[]";
    if (raw !== conflictsRaw) {
      conflictsRaw = raw;
      try { conflictsList = JSON.parse(raw); } catch (err) { conflictsList = []; }
    }
    return conflictsList;
  }

  function renderConflicts(s, e) {
    var warn = document.getElementById("conflict-warning");
    if (!warn) return;
    var hits = conflicts().filter(function (c) { return c.start <= e && s <= c.end; });
    if (!hits.length) {
      warn.hidden = true;
      warn.textContent = "";
      return;
    }
    var parts = hits.map(function (c) {
      return c.owner + " (" + c.status + ", " + pretty(c.start) +
        (c.end !== c.start ? " \u2013 " + pretty(c.end) : "") + ")";
    });
    // Expose the live region before inserting text: a hidden element is absent
    // from the accessibility tree, so assistive tech may never observe text
    // mutated while it stays hidden.
    warn.hidden = false;
    warn.textContent = "Heads up: this range overlaps " + parts.join("; ") +
      ". Overlaps are fine: an admin resolves conflicts.";
  }

  // renderSummary is the single source of truth for the live range feedback:
  // the day-count line plus the advisory clash warning. Drag preview, keyboard
  // picks, typed dates, and post-swap sync all route through it.
  function renderSummary(s, e) {
    var hint = document.getElementById("pick-hint");
    if (!hint) return;
    hint.hidden = false;
    if (s && e && s <= e) {
      var days = toDays(e) - toDays(s) + 1;
      // The end year anchors the range in time; the start year only appears
      // when the range crosses a year boundary.
      var crossYear = s.slice(0, 4) !== e.slice(0, 4);
      hint.textContent = "Selected " + pretty(s, crossYear) + " \u2013 " + pretty(e, true) +
        " \u00b7 " + days + (days === 1 ? " day" : " days");
      renderConflicts(s, e);
    } else {
      hint.textContent = DEFAULT_HINT;
      var warn = document.getElementById("conflict-warning");
      if (warn) { warn.hidden = true; warn.textContent = ""; }
    }
  }

  function setRange(a, b) {
    var x = a <= b ? a : b, y = a <= b ? b : a;
    // Clamp to the max request length so the form never submits an invalid span.
    if (toDays(y) - toDays(x) + 1 > maxSpan()) y = toKey(toDays(x) + maxSpan() - 1);
    if (x === lo && y === hi) return;
    lo = x; hi = y;
    paint();
    showHint(false);
  }

  function showHint(commit) {
    if (lo === null) return;
    renderSummary(lo, hi);
    if (commit) {
      var startEl = document.getElementById("start_date");
      var endEl = document.getElementById("end_date");
      if (startEl) startEl.value = lo;
      if (endEl) endEl.value = hi;
    }
  }

  // syncRange mirrors the two date inputs into the calendar highlight and the
  // summary, so typing a range gets the same live feedback as dragging. An
  // incomplete or reversed pair keeps the neutral hint and drops the highlight.
  function syncRange() {
    var startEl = document.getElementById("start_date");
    var endEl = document.getElementById("end_date");
    if (!startEl || !endEl) return;
    var s = startEl.value, e = endEl.value;
    if (s && e && s <= e) {
      lo = s; hi = e;
    } else {
      lo = hi = null;
    }
    paint();
    renderSummary(s, e);
  }

  // Delegated so the listeners survive htmx swapping #request-form (which
  // replaces the inputs) on validation errors.
  document.addEventListener("input", function (e) {
    var id = e.target && e.target.id;
    if (id === "start_date" || id === "end_date") syncRange();
  });

  // After a swap the inputs may carry server-rendered values (a 422 keeps them
  // for inline correction); rebuild the summary so feedback survives the swap.
  document.body.addEventListener("htmx:afterSwap", syncRange);

  // A full-page render (a non-htmx validation failure keeps server-rendered
  // dates in the inputs) never fires afterSwap, so seed the summary and
  // advisory once on load to keep them consistent with the form values.
  syncRange();

  // Selectable cells: in-month (data-date) and not already past.
  function cellAt(e) {
    var w = wrap();
    if (!w) return null;
    var el = document.elementFromPoint(e.clientX, e.clientY);
    if (!el || !w.contains(el)) return null;
    var cell = el.closest(".cal-cell[data-date]");
    if (!cell || cell.classList.contains("past")) return null;
    return cell;
  }

  document.addEventListener("pointerdown", function (e) {
    var w = wrap();
    if (!w) return;
    var cell = e.target.closest ? e.target.closest(".cal-cell[data-date]") : null;
    if (!cell || !w.contains(cell) || cell.classList.contains("past")) return;
    if (e.pointerType === "mouse") e.preventDefault(); // don't start a text selection
    dragging = true;
    pending = true;
    anchor = cell.dataset.date;
    setRange(anchor, anchor);
  });

  document.addEventListener("pointermove", function (e) {
    if (!dragging) return;
    var cell = cellAt(e);
    if (cell) setRange(anchor, cell.dataset.date);
  });

  function finish() {
    if (!dragging) return;
    dragging = false;
    pending = false;
    anchor = null; // keyboard picks start fresh after a mouse drag
    if (lo !== null) showHint(true); // write into the form inputs
  }

  document.addEventListener("pointerup", finish);
  document.addEventListener("pointercancel", function () { dragging = false; });

  // --- Keyboard access -------------------------------------------------------
  // The grid uses a roving tabindex: exactly one cell per month is tabbable
  // (the server marks today, or the first open day). Arrows move focus by a
  // day/week skipping past days, Enter or Space picks the range endpoints,
  // Shift+arrows extend a pending pick like a drag would, Escape clears.

  function focusCell(cell) {
    var grid = cell.closest(".cal-month");
    if (grid) {
      var prev = grid.querySelector('.cal-cell[tabindex="0"]');
      if (prev && prev !== cell) prev.tabIndex = -1;
    }
    cell.tabIndex = 0;
    cell.focus();
  }

  // Walk from a cell by a day delta inside its month, skipping past days.
  function stepCell(cell, days) {
    var grid = cell.closest(".cal-month");
    if (!grid) return null;
    for (var n = toDays(cell.dataset.date) + days, guard = 0; guard < 64; n += (days > 0 ? 1 : -1), guard++) {
      var el = grid.querySelector('.cal-cell[data-date="' + toKey(n) + '"]');
      if (!el) return null; // walked out of the month
      if (!el.classList.contains("past")) return el;
    }
    return null;
  }

  // Enter/Space: first press anchors the start, the next completes (or,
  // for an earlier day, restarts) the range.
  function pick(cell) {
    var d = cell.dataset.date;
    if (!pending || !anchor || d < anchor) {
      pending = true;
      anchor = d;
      setRange(d, d);
    } else {
      setRange(anchor, d);
      pending = false;
      anchor = null;
    }
    showHint(true);
  }

  document.addEventListener("keydown", function (e) {
    var cell = e.target && e.target.closest ? e.target.closest(".cal-cell[data-date]") : null;
    if (!cell || cell.classList.contains("past")) return; // past days are inert
    var days = 0;
    switch (e.key) {
      case "ArrowRight": days = 1; break;
      case "ArrowLeft": days = -1; break;
      case "ArrowDown": days = 7; break;
      case "ArrowUp": days = -7; break;
      case "Enter":
      case " ":
        e.preventDefault();
        pick(cell);
        return;
      case "Escape":
        if (pending) clearSel();
        return;
      case "Home":
      case "End": {
        var row = cell.closest(".cal-row");
        if (!row) return;
        var opts = row.querySelectorAll(".cal-cell[data-date]:not(.past)");
        if (!opts.length) return;
        e.preventDefault();
        focusCell(e.key === "Home" ? opts[0] : opts[opts.length - 1]);
        return;
      }
      default:
        return;
    }
    e.preventDefault();
    var target = stepCell(cell, days);
    if (!target) return;
    focusCell(target);
    if (e.shiftKey) {
      if (!pending) {
        pending = true;
        anchor = cell.dataset.date;
      }
      setRange(anchor, target.dataset.date);
      showHint(true);
    }
  });

  // Keep the roving tabindex on whichever cell receives focus (Tab, click).
  // Past cells are skipped so a stray click never moves the anchor off an
  // open day.
  document.addEventListener("focusin", function (e) {
    var cell = e.target && e.target.closest ? e.target.closest(".cal-cell[data-date]") : null;
    if (!cell || cell.classList.contains("past") || cell.tabIndex === 0) return;
    var grid = cell.closest(".cal-month");
    if (grid) {
      var prev = grid.querySelector('.cal-cell[tabindex="0"]');
      if (prev && prev !== cell) prev.tabIndex = -1;
    }
    cell.tabIndex = 0;
  });
})();
