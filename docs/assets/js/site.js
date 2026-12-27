const $ = (selector) => document.querySelector(selector);

// Theme: follow the system until the reader picks the other one.
const root = document.documentElement;
const systemDark = matchMedia("(prefers-color-scheme: dark)");
const toggle = $(".theme-toggle");
toggle.hidden = false;
toggle.addEventListener("click", () => {
  const system = systemDark.matches ? "dark" : "light";
  const next = (root.dataset.theme || system) === "dark" ? "light" : "dark";
  if (next === system) delete root.dataset.theme;
  else root.dataset.theme = next;
  try {
    if (next === system) localStorage.removeItem("acor-theme");
    else localStorage.setItem("acor-theme", next);
  } catch { /* storage blocked: the choice lasts for this page */ }
});

for (const block of document.querySelectorAll(".highlight")) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "copy";
  button.textContent = "Copy";
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(block.querySelector("code").textContent.trimEnd());
      button.textContent = "Copied";
    } catch {
      button.textContent = "Copy failed";
    }
    setTimeout(() => { button.textContent = "Copy"; }, 1500);
  });
  block.append(button);
}

const tocLinks = [...document.querySelectorAll(".toc a")];
const headings = tocLinks.map((a) => document.getElementById(decodeURIComponent(a.hash.slice(1))));
function markSection() {
  const current = headings.findLastIndex((h) => h && h.getBoundingClientRect().top < 100);
  tocLinks.forEach((a, i) => a.classList.toggle("active", i === current));
}
if (tocLinks.length) {
  addEventListener("scroll", markSection, { passive: true });
  markSection();
}

const dialog = $("dialog.search");
const input = dialog.querySelector("input");
const status = dialog.querySelector(".search-status");
const list = dialog.querySelector("ul");
let index;

function search(pages, query) {
  const terms = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (!terms.length) return [];
  return pages
    .map((page) => {
      const title = page.title.toLowerCase();
      const text = page.text.toLowerCase();
      if (!terms.every((t) => title.includes(t) || text.includes(t))) return null;
      const score = terms.reduce((sum, t) => sum + (title.includes(t) ? 100 : 0) + Math.min(text.split(t).length - 1, 20), 0);
      const at = Math.max(0, text.indexOf(terms[0]));
      return { page, score, snippet: page.text.slice(Math.max(0, at - 50), at + 110).replace(/\s+/g, " ") };
    })
    .filter(Boolean)
    .sort((a, b) => b.score - a.score);
}

async function render() {
  const query = input.value.trim();
  if (!index) {
    status.textContent = "Loading…";
    try {
      const response = await fetch(dialog.dataset.index);
      if (!response.ok) throw new Error(response.status);
      index = await response.json();
    } catch {
      status.textContent = "The search index did not load. Type again to retry.";
      return;
    }
    if (query !== input.value.trim()) return render();
  }
  const results = search(index, query);
  status.textContent = query ? (results.length ? `${results.length} page${results.length > 1 ? "s" : ""}` : `No pages match “${query}”.`) : "";
  list.replaceChildren(...results.map(({ page, snippet }) => {
    const item = document.createElement("li");
    const link = document.createElement("a");
    const title = document.createElement("strong");
    const section = document.createElement("small");
    const text = document.createElement("span");
    link.href = page.url;
    title.textContent = page.title;
    section.textContent = page.section;
    text.textContent = snippet;
    link.append(title, section, text);
    item.append(link);
    return item;
  }));
}

function openSearch() {
  if (dialog.open) return;
  dialog.showModal();
  input.select();
  render();
}

const opener = $(".search-open");
opener.hidden = false;
opener.addEventListener("click", openSearch);
input.addEventListener("input", render);
dialog.querySelector(".search-close").addEventListener("click", () => dialog.close());
dialog.addEventListener("click", (e) => { if (e.target === dialog) dialog.close(); });
dialog.querySelector("form").addEventListener("submit", (e) => {
  e.preventDefault();
  list.querySelector("a")?.click();
});
document.addEventListener("keydown", (e) => {
  const typing = e.target.closest?.("input, textarea, [contenteditable]");
  if ((e.key === "/" && !typing && !e.metaKey && !e.ctrlKey && !e.altKey) || (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey))) {
    e.preventDefault();
    openSearch();
  }
});
