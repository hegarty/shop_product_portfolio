// Copy-to-clipboard for the reserved SKU. Falls back to selecting the text
// when the Clipboard API is unavailable or denied.
document.addEventListener("click", async (ev) => {
  const btn = ev.target.closest("[data-copy]");
  if (!btn) return;
  const input = document.getElementById(btn.dataset.copy);
  const out = document.querySelector("[data-testid=copy-feedback]");
  input.select();
  try {
    await navigator.clipboard.writeText(input.value);
    out.textContent = "Copied " + input.value;
  } catch (e) {
    out.textContent = "Selected — press Ctrl/Cmd+C to copy";
  }
});
