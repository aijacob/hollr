// Article feedback buttons on help center pages.
document.querySelectorAll(".feedback").forEach((box) => {
  box.addEventListener("click", async (e) => {
    const b = e.target.closest("button[data-helpful]");
    if (!b) return;
    try {
      await fetch("/help/feedback/" + box.dataset.article, { method: "POST", headers: { "Content-Type": "application/json", "X-Hollr": "1" },
        body: JSON.stringify({ helpful: b.dataset.helpful === "1" }) });
    } catch {}
    box.textContent = box.dataset.thanks;
  });
});
