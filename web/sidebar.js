// Remembers which sidebar groups the user collapsed, per group type.
"use strict";
(() => {
  const KEY = "hjem.sidebar.collapsed";
  let collapsed = {};
  try {
    collapsed = JSON.parse(localStorage.getItem(KEY)) || {};
  } catch {
    collapsed = {};
  }
  for (const group of document.querySelectorAll(".sidebar details[data-group]")) {
    if (collapsed[group.dataset.group]) group.open = false;
    group.addEventListener("toggle", () => {
      collapsed[group.dataset.group] = !group.open;
      try {
        localStorage.setItem(KEY, JSON.stringify(collapsed));
      } catch {
        // Private browsing or blocked storage: collapse state just won't persist.
      }
    });
  }
})();

(() => {
  const menu = document.getElementById("pin-menu");
  if (typeof menu.showPopover !== "function") return;

  const action = menu.querySelector("button");
  let pinButton;
  document.addEventListener("contextmenu", (event) => {
    const button = event.target.closest(".pinnable")?.querySelector(".pin-button");
    if (!button) return;

    event.preventDefault();
    pinButton = button;
    action.textContent = button.title;
    menu.hidden = false;
    menu.showPopover();
    const bounds = event.target.getBoundingClientRect();
    const keyboard = event.clientX === 0 && event.clientY === 0;
    const x = keyboard ? bounds.left : event.clientX;
    const y = keyboard ? bounds.bottom : event.clientY;
    menu.style.left = `${Math.max(0, Math.min(x, document.documentElement.clientWidth - menu.offsetWidth))}px`;
    menu.style.top = `${Math.max(0, Math.min(y, document.documentElement.clientHeight - menu.offsetHeight))}px`;
    action.focus({ preventScroll: true });
  });

  action.addEventListener("click", () => {
    menu.hidePopover();
    pinButton.form.requestSubmit(pinButton);
  });
})();
