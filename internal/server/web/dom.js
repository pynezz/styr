// Text always goes in as text nodes, never as markup.
export function h(tag, props = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (k === "style") el.style.cssText = v;
    else if (k === "value") el.value = v;
    else if (k === "checked") el.checked = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  // <select value> only sticks once the options exist.
  el.append(...children.flat().filter((c) => c !== null && c !== undefined && c !== false));
  if (tag === "select" && props && props.value !== undefined) el.value = props.value;
  return el;
}
