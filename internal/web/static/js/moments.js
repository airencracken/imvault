// SPDX-License-Identifier: AGPL-3.0-or-later

document.querySelectorAll("[data-moment]").forEach(function (form) {
  var picks = Array.from(form.querySelectorAll('input[name="files"]'));
  var tools = form.querySelector("[data-moment-actions]");
  function refresh() {
    var selected = picks.filter(function (box) { return box.checked; });
    form.querySelector("[data-picked]").textContent = selected.length + " selected";
    form.querySelector('[type="submit"]').disabled = !selected.length;
    var tiles = selected.slice(0, 4).map(function (box) {
      return box.closest("label").querySelector("img").cloneNode();
    });
    form.querySelector(".moment-preview").replaceChildren(...tiles);
  }
  tools.hidden = false;
  tools.addEventListener("click", function (event) {
    var choice = event.target.closest("button");
    if (!choice) return;
    picks.forEach(function (box) {
      box.checked = choice.value === "all" ||
        (choice.value === "suggested" && box.defaultChecked) ||
        (choice.value === "favorites" && box.hasAttribute("data-favorite"));
    });
    refresh();
  });
  form.addEventListener("change", refresh);
  window.addEventListener("pageshow", refresh);
});
