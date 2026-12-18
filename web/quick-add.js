const careItemPicker = document.querySelector("#quick-add-item");
const carePanels = document.querySelectorAll("[data-care-summary], [data-care-history]");
const careStateTimers = document.querySelectorAll("[data-care-state-since]");

if (careItemPicker) {
  function showSelectedCare() {
    for (const panel of carePanels) {
      const child = panel.dataset.careSummary ?? panel.dataset.careHistory;
      panel.hidden = child !== careItemPicker.value;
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
