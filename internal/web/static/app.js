"use strict";

const texts = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

for (const time of document.querySelectorAll("time[datetime]")) {
  time.title = time.dateTime;
  time.textContent = texts.format(new Date(time.dateTime));
}

for (const control of document.querySelectorAll("[data-copy], [data-pick-all]")) {
  control.hidden = false;
}

document.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-copy]");
  if (!button) {
    return;
  }
  const label = button.textContent;
  try {
    await navigator.clipboard.writeText(document.getElementById(button.dataset.copy).textContent);
    button.textContent = "Copied";
  } catch {
    button.textContent = "Not copied";
  }
  setTimeout(() => {
    button.textContent = label;
  }, 2000);
});

document.addEventListener("change", (event) => {
  if (event.target.matches("[data-pick-all] input")) {
    for (const box of document.querySelectorAll("input[name=uid]")) {
      box.checked = event.target.checked;
    }
  }
});
