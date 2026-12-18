const careItemPicker = document.querySelector("#quick-add-item");
const carePanels = document.querySelectorAll("[data-care-summary], [data-care-history]");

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
