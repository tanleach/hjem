const careItemPicker = document.querySelector("#quick-add-item");
const careUndoChild = document.querySelector("#care-undo-child");
const bottleAmount = document.querySelector("#bottle-amount");

for (const fieldset of document.querySelectorAll("[data-growth-unit]")) {
  const unit = fieldset.querySelector("select");
  const extra = fieldset.querySelector("[data-growth-extra]");
  const input = extra.querySelector("input");
  function updateExtraUnit() {
    const useExtra = unit.value === fieldset.dataset.growthUnit;
    extra.hidden = !useExtra;
    input.disabled = !useExtra;
  }
  unit.addEventListener("change", updateExtraUnit);
  window.addEventListener("pageshow", updateExtraUnit);
  updateExtraUnit();
  fieldset.addEventListener("keydown", event => {
    if (event.target instanceof HTMLInputElement && event.key === "Enter" && !event.isComposing) {
      event.preventDefault();
      event.target.form.requestSubmit(fieldset.querySelector("button"));
    }
  });
}

bottleAmount?.addEventListener("keydown", event => {
  if (event.key === "Enter" && !event.isComposing) {
    event.preventDefault();
    bottleAmount.form.requestSubmit(document.querySelector("#log-bottle"));
  }
});

if (careItemPicker) {
  function showSelectedCare() {
    document.querySelector("#care-shortcuts").hidden = false;
    for (const panel of document.querySelectorAll("[data-care-summary], [data-care-history], [data-care-growth], [data-care-buttons]")) {
      const child = panel.dataset.careSummary ?? panel.dataset.careHistory ?? panel.dataset.careGrowth ?? panel.dataset.careButtons;
      panel.hidden = child !== careItemPicker.value;
      if (panel.dataset.careButtons) {
        for (const button of panel.querySelectorAll("button")) button.disabled = panel.hidden;
      }
    }
    document.querySelector("#care-date-child").value = careItemPicker.value;
    if (careUndoChild) {
      careUndoChild.value = careItemPicker.value;
    }
    for (const link of document.querySelectorAll("[data-care-date-link]")) {
      const url = new URL(link.href);
      url.searchParams.set("child", careItemPicker.value);
      link.href = url.href;
    }
  }

  careItemPicker.addEventListener("change", showSelectedCare);
  showSelectedCare();
  const live = document.querySelector("#care-live");
  let version = "initial";
  let refreshing = false;

  // Keep the active form and its draft intact across household updates.
  function refreshPanels(next) {
    const picker = next.querySelector("#quick-add-item");
    if (!picker) throw new Error("Child list changed");
    const selected = careItemPicker.value;
    const pickerChanged = picker.innerHTML !== careItemPicker.innerHTML;
    if (pickerChanged && document.activeElement !== careItemPicker) {
      careItemPicker.replaceChildren(...picker.children);
      careItemPicker.value = selected;
    }
    let complete = !pickerChanged || document.activeElement !== careItemPicker;
    for (const id of ["care-shortcuts", "care-overview", "care-records"]) {
      const current = document.getElementById(id);
      const replacement = next.getElementById(id);
      if (!replacement) throw new Error("Incomplete care page");
      if (current.contains(document.activeElement) && document.activeElement.matches('input[type="date"], button, a')) {
        complete = false;
        continue;
      }
      let restoreFocus;
      for (const panel of current.querySelectorAll("[data-care-buttons], [data-care-summary]")) {
        const key = panel.dataset.careButtons ? "data-care-buttons" : "data-care-summary";
        const target = replacement.querySelector(`[${key}="${panel.getAttribute(key)}"]`);
        if (!target) continue;
        const details = target.querySelector("details");
        if (details) details.open = !!panel.querySelector("details[open]");
        const month = target.querySelector(".show-month");
        if (month) month.checked = !!panel.querySelector(".show-month:checked");
        if (panel.contains(document.activeElement)) {
          restoreFocus = target.querySelector(document.activeElement.matches("summary") ? "summary" : ".show-month");
        }
      }
      const date = current.querySelector('input[type="date"]');
      if (date && date.value !== date.defaultValue) replacement.querySelector('input[type="date"]').value = date.value;
      const scroll = current.querySelector("[data-care-summary]:not([hidden]) .ledger-scroll");
      const left = scroll?.scrollLeft;
      current.replaceWith(replacement);
      restoreFocus?.focus({preventScroll: true});
      if (left) {
        const target = replacement.querySelector("[data-care-summary]:not([hidden]) .ledger-scroll");
        if (target) target.scrollLeft = left;
      }
    }
    showSelectedCare();
    return complete;
  }

  async function refreshCare() {
    if (document.hidden || refreshing) return;
    refreshing = true;
    try {
      const url = new URL("/quick-add", location.origin);
      const date = new URL(location.href).searchParams.get("date");
      if (date) url.searchParams.set("date", date);
      url.searchParams.set("child", careItemPicker.value);
      const response = await fetch(url, {
        headers: {"X-Care-Version": version}, cache: "no-store", signal: AbortSignal.timeout(8000)
      });
      if (!response.ok) throw new Error("Care unavailable");
      if (response.status !== 204) {
        const next = new DOMParser().parseFromString(await response.text(), "text/html");
        version = refreshPanels(next) ? response.headers.get("X-Care-Version") || "initial" : "initial";
      }
      live.textContent = "● Live";
      live.dataset.live = "true";
    } catch {
      live.textContent = "Updates paused · retrying";
      live.dataset.live = "false";
    } finally {
      refreshing = false;
    }
  }

  window.addEventListener("pageshow", () => {
    showSelectedCare();
    refreshCare();
  });
  document.addEventListener("visibilitychange", refreshCare);
  window.setInterval(refreshCare, 10000);
}
