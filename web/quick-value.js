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

const removal = document.querySelector("#remove-shortcut");
if (removal?.showModal) {
  const shortcuts = document.querySelector("#quick-shortcuts");
  const submit = removal.querySelector("[name=remove]");
  let timer;
  let held = false;
  let start;

  function confirmRemoval(button) {
    clearTimeout(timer);
    if (removal.open) return;
    submit.value = button.value;
    removal.querySelector("h2 span").textContent = button.value;
    removal.showModal();
  }

  removal.querySelector("[type=button]").addEventListener("click", () => removal.close());
  document.addEventListener("submit", event => {
    if (event.submitter?.name !== "remove" || event.submitter === submit) return;
    event.preventDefault();
    confirmRemoval(event.submitter);
  });
  shortcuts.addEventListener("contextmenu", event => {
    const button = event.target.closest("button");
    if (!button) return;
    event.preventDefault();
    held = true;
    confirmRemoval(button);
  });

  // iOS Safari doesn't consistently dispatch contextmenu on buttons.
  shortcuts.addEventListener("touchstart", event => {
    clearTimeout(timer);
    held = false;
    const button = event.target.closest("button");
    if (!button || event.touches.length !== 1) return;
    start = event.touches[0];
    timer = setTimeout(() => {
      held = true;
      confirmRemoval(button);
    }, 550);
  }, { passive: true });
  shortcuts.addEventListener("touchmove", event => {
    const touch = event.touches[0];
    if (start && Math.hypot(touch.clientX - start.clientX, touch.clientY - start.clientY) > 10) {
      clearTimeout(timer);
    }
  }, { passive: true });
  shortcuts.addEventListener("touchcancel", () => clearTimeout(timer));
  shortcuts.addEventListener("touchend", event => {
    clearTimeout(timer);
    if (held && event.cancelable) event.preventDefault();
  }, { passive: false });
  shortcuts.addEventListener("click", event => {
    if (removal.open) event.preventDefault();
  });
}
