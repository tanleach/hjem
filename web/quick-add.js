const careItemPicker = document.querySelector("#quick-add-item");
const careSummaries = document.querySelectorAll("[data-care-summary]");

if (careItemPicker) {
  function showSelectedSummary() {
    for (const summary of careSummaries) {
      summary.hidden = summary.dataset.careSummary !== careItemPicker.value;
    }
  }

  careItemPicker.addEventListener("change", showSelectedSummary);
  window.addEventListener("pageshow", showSelectedSummary);
}
