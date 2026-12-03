/** Saves text as a file through the browser. */
export function downloadText(name: string, text: string, type: string) {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  // After the click has started the download.
  setTimeout(() => URL.revokeObjectURL(url));
}
