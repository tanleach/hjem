const valueDialog = document.querySelector("#quick-value");
if (valueDialog?.showModal) {
  const form = valueDialog.querySelector("form");
  const fields = form.elements;
  valueDialog.querySelector("[data-cancel]").addEventListener("click", () => valueDialog.close());

  // The Children page replaces shortcut buttons during live updates.
  document.addEventListener("submit", event => {
    if (event.submitter?.name !== "prompt") return;
    event.preventDefault();
    const source = event.target.elements;
    const item = source.namedItem("item");
    form.reset();
    fields.kind.value = event.submitter.value;
    fields.namedItem("item").value = item.value;
    fields.when.value = source.when?.value ?? "";
    valueDialog.querySelector("h2").textContent = fields.kind.value;
    if (item.selectedOptions) {
      valueDialog.querySelector("[data-value-item]").textContent = item.selectedOptions[0].textContent;
    }
    valueDialog.showModal();
  });
}
