// A copy button on every block of commands. Without this script the pages read the same.
for (const pre of document.querySelectorAll("pre.code:not(.out)")) {
  if (!navigator.clipboard) break;
  const text = pre.textContent;
  const button = document.createElement("button");
  button.type = "button";
  button.className = "copy";
  button.textContent = "Copy";
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(text);
      button.textContent = "Copied";
    } catch {
      button.textContent = "Select and copy";
    }
    setTimeout(() => (button.textContent = "Copy"), 1500);
  });
  const box = document.createElement("div");
  box.className = "copybox";
  pre.replaceWith(box);
  box.append(pre, button);
}
