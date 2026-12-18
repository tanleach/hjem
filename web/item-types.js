const field = document.querySelector("#item-type-field");
const input = document.querySelector("#item-type");
const suggestions = document.querySelector("#item-type-suggestions");
const types = Array.from(input.list.options, option => option.value);

// Keep the native suggestions available when JavaScript is disabled.
input.removeAttribute("list");
input.autocomplete = "off";

function showMatches() {
  const query = input.value.trim().toLowerCase();
  const matches = types.filter(type => type.toLowerCase().includes(query));
  suggestions.replaceChildren(...matches.map(type => {
    const entry = document.createElement("li");
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = type;
    button.addEventListener("click", () => {
      input.value = type;
      input.focus();
      suggestions.hidden = true;
    });
    entry.append(button);
    return entry;
  }));
  suggestions.hidden = matches.length === 0;
}

input.addEventListener("input", showMatches);
input.addEventListener("focus", showMatches);
input.addEventListener("click", () => {
  if (suggestions.hidden) showMatches();
});
field.addEventListener("focusout", event => {
  if (!field.contains(event.relatedTarget)) suggestions.hidden = true;
});
field.addEventListener("keydown", event => {
  if (event.key === "Escape" && !suggestions.hidden) {
    input.focus();
    suggestions.hidden = true;
  }
});
