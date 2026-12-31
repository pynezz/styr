// A small Markdown renderer that only ever creates DOM nodes. Repository files
// are untrusted, so no HTML from them is ever parsed.
import { h } from "./dom.js";

const INLINE = /(`[^`]+`)|(\*\*[^*]+\*\*)|(\[[^\]]*\]\([^)\s]+\))|(\*[^*\s][^*]*\*)/;

function inline(text) {
  const out = [];
  let rest = text;
  for (let m; (m = INLINE.exec(rest)); rest = rest.slice(m.index + m[0].length)) {
    out.push(rest.slice(0, m.index));
    const t = m[0];
    if (m[1]) out.push(h("code", {}, t.slice(1, -1)));
    else if (m[2]) out.push(h("strong", {}, ...inline(t.slice(2, -2))));
    else if (m[3]) {
      const [, label, url] = /\[([^\]]*)\]\(([^)]+)\)/.exec(t);
      // Only web links are clickable; anything else stays as text.
      out.push(/^https?:\/\//i.test(url) ? h("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, label) : h("span", { title: url }, label));
    } else out.push(h("em", {}, t.slice(1, -1)));
  }
  out.push(rest);
  return out;
}

export function markdown(src) {
  const root = h("div", { class: "md" });
  const lines = src.replace(/\r\n/g, "\n").replace(/<!--[\s\S]*?-->/g, "").split("\n");
  let i = 0;
  if (lines[0] === "---") {
    const end = lines.indexOf("---", 1);
    if (end > 0) i = end + 1;
  }
  const item = /^(\s*)([-*+]|\d+\.) (.*)$/;
  while (i < lines.length) {
    const l = lines[i];
    let m;
    if (l.trim() === "") i++;
    else if (/^\s*```/.test(l)) {
      const code = [];
      for (i++; i < lines.length && !/^\s*```/.test(lines[i]); i++) code.push(lines[i]);
      i++;
      root.append(h("pre", {}, h("code", {}, code.join("\n"))));
    } else if ((m = /^(#{1,6}) (.*)$/.exec(l))) {
      root.append(h("h" + Math.min(m[1].length, 3), {}, ...inline(m[2])));
      i++;
    } else if (l.startsWith("|") && /^\|[\s:|-]+\|?$/.test(lines[i + 1] || "")) {
      const cells = (row) => row.replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
      const table = h("table", {}, h("tr", {}, ...cells(l).map((c) => h("th", {}, ...inline(c)))));
      for (i += 2; i < lines.length && lines[i].startsWith("|"); i++) table.append(h("tr", {}, ...cells(lines[i]).map((c) => h("td", {}, ...inline(c)))));
      root.append(table);
    } else if ((m = item.exec(l))) {
      const list = h(/\d/.test(m[2]) ? "ol" : "ul");
      for (; i < lines.length && (m = item.exec(lines[i])); i++) {
        let text = m[3];
        const box = /^\[([ xX])\] (.*)$/.exec(text);
        if (box) text = box[2];
        const li = h("li", { style: m[1] ? `margin-left:${m[1].length * 8}px` : null }, box ? h("input", { type: "checkbox", checked: box[1] !== " ", disabled: true }) : null, box ? " " : null, ...inline(text));
        while (i + 1 < lines.length && /^\s{2,}\S/.test(lines[i + 1]) && !item.test(lines[i + 1])) li.append(" ", ...inline(lines[++i].trim()));
        list.append(li);
      }
      root.append(list);
    } else {
      const para = [l];
      for (i++; i < lines.length && lines[i].trim() && !/^(#|```|\||\s*([-*+]|\d+\.) )/.test(lines[i]); i++) para.push(lines[i]);
      root.append(h("p", {}, ...inline(para.join(" "))));
    }
  }
  return root;
}
