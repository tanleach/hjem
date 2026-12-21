const careItemPicker = document.querySelector("#quick-add-item");
const carePanels = document.querySelectorAll("[data-care-summary], [data-care-history], [data-care-growth]");
const careStateTimers = document.querySelectorAll("[data-care-state-since]");
const careDateChild = document.querySelector("#care-date-child");
const careUndoChild = document.querySelector("#care-undo-child");
const careDateLinks = document.querySelectorAll("[data-care-date-link]");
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
    for (const panel of carePanels) {
      const child = panel.dataset.careSummary ?? panel.dataset.careHistory ?? panel.dataset.careGrowth;
      panel.hidden = child !== careItemPicker.value;
    }
    careDateChild.value = careItemPicker.value;
    if (careUndoChild) {
      careUndoChild.value = careItemPicker.value;
    }
    for (const link of careDateLinks) {
      const url = new URL(link.href);
      url.searchParams.set("child", careItemPicker.value);
      link.href = url.href;
    }
  }

  careItemPicker.addEventListener("change", showSelectedCare);
  window.addEventListener("pageshow", showSelectedCare);
}

if (careStateTimers.length) {
  function updateCareDurations() {
    const now = Date.now() / 1000;
    for (const timer of careStateTimers) {
      const minutes = Math.floor((now - Number(timer.dataset.careStateSince)) / 60);
      const hours = Math.floor(minutes / 60);
      const remainder = minutes % 60;
      if (minutes < 1) {
        timer.textContent = "Under 1 min";
      } else if (!hours) {
        timer.textContent = `${minutes} min`;
      } else {
        timer.textContent = remainder ? `${hours} hr ${remainder} min` : `${hours} hr`;
      }
    }
  }

  window.addEventListener("pageshow", updateCareDurations);
  window.setInterval(updateCareDurations, 15_000);
}
