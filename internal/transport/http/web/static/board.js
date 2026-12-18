// The board's only script, served by the broker itself under a policy that
// allows no other. It never builds HTML: it only reads attributes the
// broker wrote and sets text or properties.
"use strict";
(function () {
  // Show each time in the reader's own zone; the broker writes UTC.
  for (const el of document.querySelectorAll("time[datetime]")) {
    const d = new Date(el.dateTime);
    if (!Number.isNaN(d.getTime())) {
      el.title = el.textContent;
      el.textContent = d.toLocaleString();
    }
  }
  // A form marked once sends one post: its button stays down after a click.
  for (const form of document.querySelectorAll("form.once")) {
    form.addEventListener("submit", () => {
      for (const b of form.querySelectorAll("button[type=submit]")) {
        b.disabled = true;
      }
    });
  }
})();
