// The board's only script, served by the broker itself under a policy that
// allows no other. It never builds HTML: it reads attributes the broker
// wrote, sets text or properties, and puts in the page sections of it that
// the broker rendered and escaped, parsed inert in a <template>, through
// the one Trusted Types policy the page allows.
"use strict";
(function () {
  // The one Trusted Types policy the page allows. The only HTML it passes
  // is a section the broker rendered and escaped; a browser without
  // Trusted Types takes the string as it is.
  const policy = window.trustedTypes
    ? window.trustedTypes.createPolicy("board", { createHTML: (html) => html })
    : { createHTML: (html) => html };

  // Show each time under root in the reader's own zone; the broker writes
  // UTC.
  function localTimes(root) {
    for (const el of root.querySelectorAll("time[datetime]")) {
      const d = new Date(el.dateTime);
      if (!Number.isNaN(d.getTime())) {
        el.title = el.textContent;
        el.textContent = d.toLocaleString();
      }
    }
  }

  // Put each section the broker sent in the place of the page's section
  // with its id. A <template> parses the HTML without running or loading
  // anything in it; a section the page does not have is dropped.
  function replaceSections(html) {
    const parsed = document.createElement("template");
    parsed.innerHTML = policy.createHTML(html);
    for (const section of Array.from(parsed.content.children)) {
      const old = section.id === "" ? null : document.getElementById(section.id);
      if (old !== null) {
        old.replaceWith(section);
        localTimes(section);
      }
    }
  }

  // Follow the live route at url. The browser reconnects by itself, sending
  // the id of the last message it read so the broker sends what it missed;
  // when it gives up, open the stream again after that id, waiting longer
  // after each failure, and show stale until it is open. The broker ends a
  // stream now and then; a section it then sends again is left as it is.
  function follow(url, stale) {
    let last = "";
    let shown = "";
    let wait = 1000;
    const open = () => {
      const target = new URL(url, window.location.href);
      if (last !== "") {
        target.searchParams.set("after", last);
      }
      const source = new EventSource(target.href);
      source.addEventListener("open", () => {
        wait = 1000;
        stale.hidden = true;
      });
      source.addEventListener("message", (m) => {
        if (m.lastEventId !== "") {
          last = m.lastEventId;
        }
        if (m.data !== shown) {
          shown = m.data;
          replaceSections(shown);
        }
      });
      source.addEventListener("error", () => {
        if (source.readyState === EventSource.CLOSED) {
          stale.hidden = false;
          window.setTimeout(open, wait);
          wait = Math.min(wait * 2, 30000);
        }
      });
    };
    open();
  }

  localTimes(document);
  // A form marked once sends one post: its button stays down after a click.
  for (const form of document.querySelectorAll("form.once")) {
    form.addEventListener("submit", () => {
      for (const b of form.querySelectorAll("button[type=submit]")) {
        b.disabled = true;
      }
    });
  }
  // A page the broker keeps up to date names the route that sends it.
  const main = document.querySelector("main[data-live-url]");
  if (main !== null && "EventSource" in window) {
    follow(main.dataset.liveUrl, document.getElementById("stale"));
  }
})();
