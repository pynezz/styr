import { h, svg } from "./dom.js";
import { markdown } from "./md.js";

const $ = (id) => document.getElementById(id);
let state = null;
let stateText = "";
// Form drafts and selections survive re-renders.
const ui = { skipped: !!sessionStorage.getItem("styr-skipped"), start: null, answers: {}, idea: "", note: "", usage: [], share: 50, more: false, doc: null, run: null, launch: { kind: "task", runner: "", prompt: "", task_id: "", model: "", commands: "", level: "", budget: "" }, findMode: "staged" };

async function api(path, method = "GET", body) {
  const res = await fetch(path, { method, headers: method === "GET" ? {} : { "X-Styr": "1", "Content-Type": "application/json" }, body: body === undefined ? undefined : JSON.stringify(body) });
  const data = await res.json().catch(() => ({ error: res.statusText }));
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

function toast(msg) {
  const d = h("div", {}, msg);
  $("toast").replaceChildren(d);
  setTimeout(() => d.remove(), 6000);
}

// Run an action and report failures. act() also refreshes the page; look()
// does not, for actions that only show something.
const act = (fn, reload = true) => async (e) => {
  e?.preventDefault?.();
  const b = e?.submitter || (e?.currentTarget instanceof HTMLButtonElement ? e.currentTarget : null);
  if (b) b.disabled = true;
  try { await fn(e); if (reload) await refresh(true); } catch (err) { toast(err.message); } finally { if (b) b.disabled = false; }
};

const look = (fn) => act(fn, false);

const STATUS = { review: ["warning", "◆", "Needs review"], running: ["live", "●", "Running"], done: ["good", "✓", "Done"], merged: ["good", "✓", "Merged"], failed: ["critical", "✕", "Failed"], blocked: ["critical", "⛔", "Blocked by guard"], stopped: ["serious", "■", "Stopped"], replaced: ["good", "✓", "Redone"], testing: ["live", "●", "Testing"] };
const busy = (r) => ["running", "testing"].includes(r.status);
const badge = (tone, icon, label) => h("span", { class: "badge " + tone }, h("span", { class: "dot", "aria-hidden": "true" }, icon), label);
const runBadge = (s) => badge(...(STATUS[s] || ["info", "●", s]));
// Why a finished run cannot be merged into the current branch, if so.
const clash = (r) => (r.conflicts || []).find((c) => !c.with);
// The run that puts this one on top of the current branch, if there is one.
const redo = (r) => state.runs.find((x) => x.redoes === r.id && ["running", "review", "testing"].includes(x.status));
const jobName = (r) => (r.prompt.split("\n")[0] || r.kind) + (r.redoes ? " (redo)" : "");
const listBadge = (r) => redo(r) ? (redo(r).status === "running" ? badge("live", "↻", "Being redone") : badge("info", "↻", "Redone")) : clash(r) ? badge("serious", "▲", "Conflict") : runBadge(r.status);
const waiting = (r) => r.status === "review" && !redo(r);
const ago = (sec) => {
  const d = Math.max(0, Date.now() / 1000 - sec);
  if (d < 60) return "just now";
  if (d < 3600) return Math.floor(d / 60) + " min ago";
  if (d < 86400) return Math.floor(d / 3600) + " h ago";
  return Math.floor(d / 86400) + " d ago";
};
const card = (cls, title, ...kids) => h("section", { class: "card " + cls }, title ? h("h2", {}, title) : null, ...kids);
const head = (title, ...right) => h("div", { class: "head" }, h("h1", {}, title), h("span", { class: "spacer" }), ...right);
const empty = (text) => h("p", { class: "muted" }, text);
// The agent and permissions picked last, also used outside the job form. Until
// somebody picks one, it is the agent that did the last run.
const runner = () => {
  const ready = state.runners.filter((r) => r.available).map((r) => r.id);
  return [ui.launch.runner, state.runs[0]?.runner].find((id) => ready.includes(id)) || ready[0] || state.runners[0].id;
};
const means = () => ({ runner: runner(), model: ui.launch.model, commands: !!ui.launch.commands, network: ui.launch.commands === "network" });
const agentPick = () => h("select", { "aria-label": "Agent", value: runner(), onchange: (e) => { ui.launch.runner = e.target.value; } }, ...state.runners.map((r) => h("option", { value: r.id, disabled: !r.available }, r.name + (r.available ? "" : " (not installed)"))));
const commandsPick = () => h("select", { "aria-label": "Shell commands", title: "Commands run in Podman containers. Nothing gets installed on this machine.", value: ui.launch.commands, onchange: (e) => { ui.launch.commands = e.target.value; } },
  h("option", { value: "" }, "No shell commands"), h("option", { value: "box" }, "Commands in Podman, no network"), h("option", { value: "network" }, "Commands in Podman, may download packages"));
const LEVELS = { light: ["Light", "Small, well described and easy to check"], normal: ["Normal", "Most things"], heavy: ["Heavy", "Hard to get right, or easy to get wrong without anybody noticing"] };
const modelAt = (level) => state.models?.[runner()]?.[level]?.model || "";
const isDone = (t) => t.completed || t.status.toLowerCase() === "done";

function diffView(text) {
  return h("pre", { class: "diff scroll" }, ...text.split("\n").map((l) => h("span", { class: l.startsWith("@@") ? "hunk" : l.startsWith("+") && !l.startsWith("+++") ? "add" : l.startsWith("-") && !l.startsWith("---") ? "del" : "" }, l)));
}

function drawer(...kids) {
  const d = $("drawer");
  const close = () => { d.hidden = true; d.replaceChildren(); document.removeEventListener("keydown", esc); };
  const esc = (e) => e.key === "Escape" && close();
  const panel = h("div", { role: "dialog", "aria-modal": "true", tabindex: "-1" }, h("div", { class: "line", style: "justify-content:flex-end" }, h("button", { onclick: close }, "Close")), ...kids);
  d.replaceChildren(panel);
  d.className = "";
  d.hidden = false;
  // A block body: an on* property that returns false would cancel every click
  // inside the drawer, including form submits.
  // A form stays open: selecting text and letting go outside is a click here too.
  d.onclick = (e) => { if (e.target === d && !d.querySelector("form")) close(); };
  document.addEventListener("keydown", esc);
  panel.focus();
  return close;
}

// The same thing in the middle of the page, for a question or two.
function modal(...kids) {
  const close = drawer(...kids);
  $("drawer").className = "modal";
  return close;
}

/* ---------- overview ---------- */

function attention() {
  const out = [];
  const add = (tone, icon, text, href) => out.push({ tone, icon, text, href });
  if (!state.head) add("warning", "◆", "Nothing is committed yet, and agents need a first commit", "#start");
  if (state.hooks.missing.length) add("serious", "▲", "The commit guard is not installed", "#guard");
  if (state.staged_findings) add("critical", "⛔", `${state.staged_findings} private term(s) in staged changes`, "#guard");
  for (const r of state.runs) if (!(isSetup(r) && (r === setupRun() || !waiting(r))) && !redo(r) && ["review", "blocked", "failed"].includes(r.status)) add(...(clash(r) ? ["serious", "▲", `Conflicts with ${state.branch}: ${jobName(r)}`] : [STATUS[r.status][0], STATUS[r.status][1], `${STATUS[r.status][2]}: ${jobName(r)}`]), "#agents/" + r.id);
  for (const i of state.ideas) if (i.status === "open") add("warning", "◆", i.title ? `A suggestion waits for your answer: ${i.title}` : "No suggestion came out of it", "#brainstorming");
  const open = new Set(state.board.tasks.filter((t) => !isDone(t)).map((t) => t.id.toLowerCase()));
  for (const t of state.board.tasks) {
    const waits = t.dependencies.filter((d) => open.has(d.toLowerCase()));
    if (!isDone(t) && t.status.toLowerCase().includes("progress") && waits.length) add("warning", "◆", `${t.id} is in progress but waits for ${waits.join(", ")}`, "#tasks");
  }
  for (const t of state.board.tasks) if (twin(t) && state.board.tasks.find((x) => x.id.toLowerCase() === t.id.toLowerCase()) === t) add("serious", "▲", `Two tasks are called ${t.id}: ${t.title}, and ${twin(t).title}`, "#tasks");
  if (state.missing.length) add("info", "●", "Missing: " + state.missing.join(", "), "#start");
  if (state.dirty.length) add("info", "●", `${state.dirty.length} uncommitted change(s)`, "#commits");
  return out;
}

// What the mouse is on, in a word or two.
const tip = (text) => ({ onmousemove: (e) => { const t = $("tip"); t.textContent = text; t.hidden = false; t.style.left = Math.min(e.clientX + 12, innerWidth - t.offsetWidth - 8) + "px"; t.style.top = e.clientY - 30 + "px"; }, onmouseleave: () => { $("tip").hidden = true; } });

// The plan as a course. Done is behind you, the star is where you are, and
// every task is a buoy. The boxes below say the same in words.
function course(finished, flying, ahead) {
  const all = [...finished, ...flying, ...ahead];
  const wave = (x, off = 0) => 50 + off + 26 * Math.sin(x / 11 + 0.9) * (0.65 + 0.35 * Math.sin(x / 31));
  const line = (from, to, off) => { let d = ""; for (let x = from; x < to; x += 0.5) d += `${d ? "L" : "M"}${x} ${wave(x, off).toFixed(2)}`; return d + `L${to} ${wave(to, off).toFixed(2)}`; };
  const at = (x) => `left:${x}%;top:${wave(x)}%`;
  const here = 2 + 96 * (finished.length / all.length);
  const star = svg("svg", { class: "star", viewBox: "0 0 24 24", style: at(here) }, svg("path", { d: "M12 1.5Q13.2 10.8 22.5 12 13.2 13.2 12 22.5 10.8 13.2 1.5 12 10.8 10.8 12 1.5Z" }));
  const buoy = (t, i) => h("i", { class: isDone(t) ? "done" : flying.includes(t) ? "flying" : null, style: at(2 + 96 * ((i + 0.5) / all.length)), onclick: () => { $("tip").hidden = true; taskDrawer(t); }, ...tip(t.title) });
  return h("div", { class: "course", "aria-hidden": "true" },
    svg("svg", { class: "line", viewBox: "0 0 100 100", preserveAspectRatio: "none" }, ...[-16, 16, 30].map((off) => svg("path", { class: "echo", d: line(-60, 160, off) })), svg("path", { class: "ahead", d: line(here, 98) }), here > 2 ? svg("path", { class: "wake", d: line(2, here) }) : null),
    ...(all.length <= 60 ? all.map(buoy) : []), star);
}

function heatmap(values) {
  const max = Math.max(1, ...values);
  const day = new Date();
  day.setDate(day.getDate() - values.length + 1);
  const cells = [];
  for (let i = 0; i < day.getDay(); i++) cells.push(h("span"));
  for (const v of values) {
    const label = `${v} commit${v === 1 ? "" : "s"} on ${day.toLocaleDateString(undefined, { month: "short", day: "numeric" })}`;
    cells.push(h("i", { "data-l": v ? Math.ceil((v / max) * 4) : 0, ...tip(label) }));
    day.setDate(day.getDate() + 1);
  }
  return h("div", { class: "heat", role: "img", "aria-label": `${values.reduce((a, b) => a + b, 0)} commits in the last ${values.length} days` }, ...cells);
}

const taskList = (tasks, none) => tasks.length ? h("ul", { class: "rows" }, ...tasks.map((t) => h("li", { class: "click" }, h("a", { class: "grow", href: "#tasks", onclick: (e) => { e.preventDefault(); taskDrawer(t); } }, t.title), prioBadge(t), h("span", { class: "muted small" }, t.id)))) : empty(none);
const runList = (runs, none) => runs.length ? h("ul", { class: "rows" }, ...runs.map((r) => h("li", { class: "click" }, listBadge(r), h("a", { class: "grow", href: "#agents/" + r.id }, jobName(r)), h("span", { class: "muted small" }, ago(r.started))))) : empty(none);

function overview() {
  const tasks = state.board.tasks;
  const finished = tasks.filter(isDone), flying = tasks.filter((t) => !isDone(t) && t.status !== state.board.statuses[0]);
  const done = finished.length;
  const pct = tasks.length ? Math.round((done / tasks.length) * 100) : 0;
  const reviews = state.runs.filter(waiting), runs = state.runs.filter((r) => r.status === "running");
  const week = state.activity.slice(-7).reduce((a, b) => a + b, 0);
  // Each box opens what it counted. The details are only made when asked for.
  const stat = (n, label, title, details) => h("button", { class: "card stat", "aria-haspopup": "dialog", onclick: () => modal(h("h1", {}, title), ...details()) }, h("span", { class: "n" }, n), h("span", { class: "l" }, label));
  const recent = () => {
    const since = new Date();
    since.setHours(0, 0, 0, 0);
    since.setDate(since.getDate() - 6);
    const own = state.commits.filter((c) => c.time * 1000 >= since);
    return [own.length ? commitList(own) : empty("None. Weekends count too."), week > own.length ? h("p", { class: "muted small" }, `The newest ${own.length} of ${week}.`) : null];
  };
  const notes = attention();
  const plans = state.docs.filter((d) => d.total > 0);
  const open = new Set(tasks.filter((t) => !isDone(t)).map((t) => t.id.toLowerCase()));
  const next = tasks.filter((t) => !isDone(t) && t.status === state.board.statuses[0] && !t.dependencies.some((d) => open.has(d.toLowerCase())));
  const title = head("Overview", state.missing.length ? h("button", { onclick: () => { location.hash = "#start"; } }, "Set up this project") : null);
  const top = [
    ui.note ? h("section", { class: "card note" }, badge("warning", "◆", "Heads up"), h("span", {}, ui.note), h("button", { class: "small", onclick: () => { ui.note = ""; render(); } }, "Got it")) : null,
    setupCard(), questionsCard()];
  if (!tasks.length && state.runs.some((r) => r.kind === "setup" && r.status === "running")) return [title, ...top];
  // Cards show up once there is something to put in them.
  return [h("div", {}, title,
    tasks.length ? course(finished, flying, tasks.filter((t) => !isDone(t) && !flying.includes(t))) : null,
    h("div", { class: "stats" },
      tasks.length ? stat(pct + "%", `${done} of ${tasks.length} tasks done`, "Tasks",
        () => [h("h2", {}, `Done (${done})`), taskList(finished, "None yet."), h("h2", { style: "margin-top:20px" }, `Left (${tasks.length - done})`), taskList(tasks.filter((t) => !isDone(t)), "None. All done.")]) : null,
      tasks.length ? stat(String(flying.length), "tasks in flight", "Tasks in flight", () => [taskList(flying, "None. Nobody is working on a task right now.")]) : null,
      state.runs.length ? stat(String(runs.length), `agents running, ${reviews.length} waiting for review`, "Agents",
        () => [h("h2", {}, "Running"), runList(runs, "None."), h("h2", { style: "margin-top:20px" }, "Waiting for review"), runList(reviews, "None.")]) : null,
      state.commits.length ? stat(String(week), "commits in the last 7 days", "Commits in the last 7 days", recent) : null)),
    ...top,
    h("div", { class: "cards" },
      h("div", {},
        next.length ? card("", "Up next", h("ul", { class: "rows" }, ...next.slice(0, 5).map((t) => h("li", {}, h("a", { class: "grow", href: "#tasks", onclick: (e) => { e.preventDefault(); taskDrawer(t); } }, t.title), prioBadge(t), h("button", { class: "small", onclick: () => giveToAgent(t) }, "Give to an agent")))))
          : tasks.length ? null : card("", "Up next", empty("No tasks yet."), h("button", { onclick: () => taskForm() }, "Add the first one")),
        state.commits.length ? card("", "Latest commits", commitList(state.commits.slice(0, 6))) : null),
      h("div", {},
        card("", "Needs your attention", notes.length ? h("ul", { class: "rows" }, ...notes.slice(0, 10).map((n) => h("li", {}, badge(n.tone, n.icon, ""), h("a", { class: "grow", href: n.href }, n.text)))) : empty("Nothing. Go build something.")),
        plans.length ? card("", "Plan progress", h("ul", { class: "rows" }, ...plans.slice(0, 8).map((d) => h("li", { class: "click", onclick: () => { ui.doc = { path: d.path }; location.hash = "#docs"; } }, h("span", { class: "grow" }, d.title), h("span", { class: "muted small" }, `${d.done}/${d.total}`), h("div", { class: "meter mini", style: "width:100px;margin:0" }, h("i", { style: `width:${(d.done / d.total) * 100}%` })))))) : null),
      state.commits.length > 5 ? card("wide", "Commit activity, last 12 weeks", heatmap(state.activity)) : null),
  ];
}

/* ---------- starting a project ---------- */

const wordmark = () => h("span", {}, "st", h("span", { class: "y" }, "y"), "r");
const mark = () => h("img", { class: "mark", src: "mark.svg", alt: "" });

function start() {
  const ready = state.runners.filter((r) => r.available);
  ui.start ??= { name: state.name, purpose: "", runner: ready[0]?.id || "" };
  const d = ui.start;
  const name = h("input", { required: true, maxlength: 80, autocomplete: "off", placeholder: "Project name…", "aria-label": "Project name", value: d.name, oninput: (e) => { d.name = e.target.value; } });
  const purpose = h("textarea", { rows: 2, maxlength: 4000, placeholder: "What is this project about?", "aria-label": "What is this project about?", value: d.purpose, oninput: (e) => { d.purpose = e.target.value; },
    onkeydown: (e) => { if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); e.target.form.requestSubmit(); } } });
  const helper = ready.length
    ? h("label", { class: "small muted" }, "Then ", h("select", { "aria-label": "Agent", value: d.runner, onchange: (e) => { d.runner = e.target.value; } }, ...ready.map((r) => h("option", { value: r.id }, r.name)), h("option", { value: "" }, "nobody")), " writes the plan and the first tasks, on your own account.")
    : h("p", { class: "small muted" }, "No coding agent found, so you get the files and take it from there.");
  const form = h("form", { class: "window", onsubmit: act(async () => {
    const r = await api("/api/start", "POST", { name: d.name, purpose: d.purpose, runner: d.runner });
    ui.start = null;
    ui.note = r.note || "";
    ui.skipped = true;
    history.replaceState(null, "", "#overview");
  }) },
    h("div", { class: "bar", "aria-hidden": "true" }, h("i"), h("i"), h("i"), mark(), wordmark()),
    h("div", { class: "ask" }, mark(), h("h1", {}, "What’s your project?"), h("p", { class: "muted" }, "Give it a name and a short purpose."), name, purpose,
      h("button", { class: "primary" }, "▶  Start project"), helper,
      h("p", { class: "small muted" }, state.subfolder ? `It gets its own folder in ${state.path}.` : `It lives in ${state.path}.`, " Files you already have stay as they are.")));
  requestAnimationFrame(() => { if (document.activeElement === document.body) { name.focus(); name.select(); } });
  return [h("div", { class: "start" }, form, h("div", { class: "just", "aria-hidden": "true" }, "Just start."),
    state.waiting ? null : h("button", { class: "quiet", onclick: () => { ui.skipped = true; sessionStorage.setItem("styr-skipped", "1"); if (page() === "start") location.hash = "#overview"; else render(); } }, "Not now, take me to the dashboard"))];
}

// The card keeps its own element, so redrawing the page does not restart it.
let live = null;
// Setting up, and finishing that once the open questions have answers.
const isSetup = (r) => ["setup", "answers"].includes(r.kind);
const setupRun = () => { const r = state.runs.find(isSetup); return r && (r.status === "running" || !sessionStorage.getItem("setup-" + r.id)) ? r : null; };
function setupCard() {
  const run = setupRun();
  if (!run) return null;
  const left = state.questions.length;
  if (live?.id === run.id && live.status === run.status && live.left === left) return live.el;
  const el = h("section", { class: "card setup " + run.status });
  live = { id: run.id, status: run.status, left, el };
  const what = run.prompt.split("\n")[0];
  const close = h("button", { class: "small", onclick: () => { sessionStorage.setItem("setup-" + run.id, "1"); render(); } }, "Got it");
  const top = (title, sub, ...right) => h("div", { class: "top" }, mark(), h("div", { style: "flex:1;min-width:0" }, h("h2", { style: "margin:0" }, title), sub), ...right);
  if (run.status !== "running") {
    const words = { merged: left ? "Ready, apart from what only you know" : "Ready. Go build your thing.", done: "Nothing needed changing.", review: "Set up, but have a look before it goes in", blocked: "The guard stopped a private term from getting in", stopped: "Setup was stopped", failed: "Setup did not work out" };
    const again = h("button", { class: "primary", onclick: act(async () => { await api("/api/runs", "POST", { kind: run.kind, runner: run.runner, model: run.model, prompt: run.prompt }); }) }, "Try again");
    el.append(top(words[run.status] || run.status, run.note ? h("div", { class: "muted" }, run.note) : null,
      ["failed", "stopped"].includes(run.status) ? again : null, ["review", "blocked"].includes(run.status) ? h("button", { class: "primary", onclick: () => { location.hash = "#agents/" + run.id; } }, "Have a look") : null, close));
    if (run.result) el.append(h("div", { style: "margin-top:10px" }, markdown(run.result)));
    return el;
  }
  const now = h("div", { class: "now", "aria-live": "polite" }, "Warming up…");
  const files = h("div", { class: "files" });
  const tasks = h("div", { class: "sprout" });
  const seen = new Set();
  el.append(top(what, now, h("button", { class: "small danger", onclick: act(async () => { await api(`/api/runs/${run.id}/stop`, "POST", {}); }) }, "Stop")), files, tasks);
  let from = 0;
  const tick = async () => {
    if (live?.el !== el) return;
    try {
      const [{ run: r, events }, p] = await Promise.all([api(`/api/runs/${run.id}?from=${from}`), api(`/api/runs/${run.id}/preview`)]);
      from += events.length;
      const said = events.filter((e) => e.type === "text" && e.text.trim()).pop();
      if (said) now.textContent = said.text.trim();
      if (r.status !== "running") return void refresh(true);
      files.replaceChildren(...["PLAN.md", "AGENTS.md", "README.md"].filter((f) => run.kind === "setup" || p.docs.includes(f)).map((f) => p.docs.includes(f) ? badge("good", "✓", f) : badge("info", "○", f)));
      for (const t of p.tasks) {
        if (seen.has(t.id)) continue;
        seen.add(t.id);
        tasks.append(h("div", { class: "task" }, t.title, h("div", { class: "line small muted", style: "gap:6px;margin-top:6px;align-items:center" }, h("span", {}, t.id), prioBadge(t), t.checks ? `0/${t.checks}` : null)));
      }
    } catch { /* styr is busy or gone, the next round will tell */ }
    setTimeout(tick, 1000);
  };
  tick();
  return el;
}

// What the plan leaves open, with what it assumes until somebody knows better.
function questionsCard() {
  const qs = state.questions;
  if (!qs.length || state.runs.some((r) => isSetup(r) && (busy(r) || waiting(r)))) return null;
  const draft = (q) => (ui.answers[q.text] ??= { on: false, text: q.default });
  const picked = () => qs.filter((q) => draft(q).on);
  const go = h("button", { class: "primary" });
  const all = h("button", { type: "button", onclick: () => { const on = picked().length < qs.length; for (const s of sets) s(on); } });
  const count = () => {
    const n = picked().length;
    go.textContent = n ? `Finish setup with ${n} answer${n === 1 ? "" : "s"}` : "Finish setup";
    go.disabled = !n;
    all.textContent = n < qs.length ? "Select all" : "Select none";
  };
  const sets = [];
  const rows = qs.map((q, i) => {
    const d = draft(q);
    const tick = h("input", { type: "checkbox", id: "q" + i, checked: d.on, onchange: (e) => set(e.target.checked) });
    const row = h("li", {}, tick, h("div", { class: "q" }, h("label", { for: "q" + i }, q.text),
      h("input", { "aria-label": "Answer: " + q.text, maxlength: 2000, autocomplete: "off", value: d.text, placeholder: q.default || "Your answer", oninput: (e) => { d.text = e.target.value; set(true); } })));
    const set = (on) => { d.on = tick.checked = on; row.classList.toggle("on", on); count(); };
    sets.push(set);
    row.classList.toggle("on", d.on);
    return row;
  });
  count();
  const nobody = !state.runners.some((r) => r.available);
  return h("section", { class: "card questions" }, h("h2", {}, qs.length === 1 ? "One open question" : `${qs.length} open questions`),
    h("p", { class: "muted" }, "The plan goes with what is filled in here until you say otherwise. Pick the ones you want to settle now. The rest stay open and can wait."),
    h("form", { onsubmit: act(async () => {
      await api("/api/answers", "POST", { ...means(), answers: picked().map((q) => ({ question: q.text, answer: draft(q).text })) });
    }) }, h("ul", {}, ...rows),
      nobody ? h("p", { class: "muted small" }, "No coding agent found to work these in, so put the answers in PLAN.md yourself.")
        : h("div", { class: "line", style: "align-items:center" }, go, all, h("label", { class: "small muted" }, agentPick(), " works them into the plan and the tasks."))));
}

/* ---------- brainstorming ---------- */

const ideaRun = (i) => state.runs.find((r) => r.id === i.run);
const over = (r) => !r || ["merged", "replaced", "done"].includes(r.status);

function ideaForm() {
  const text = h("textarea", { rows: 6, required: true, maxlength: 8000, placeholder: "It would be nice if…", "aria-label": "Your suggestion", value: ui.idea, oninput: (e) => { ui.idea = e.target.value; } });
  const close = modal(h("h1", {}, "Make a suggestion"),
    h("p", { class: "muted" }, "An agent looks into it. If something has to change, it gets done and you review it like any other run. If it is just good to know, the next agent gets to hear it."),
    h("form", { class: "form", onsubmit: act(async () => {
      await api("/api/ideas", "POST", { ...means(), text: ui.idea });
      ui.idea = "";
      close();
    }) }, text, h("div", { class: "line", style: "align-items:center" }, h("button", { class: "primary" }, "Suggest it"), agentPick(), commandsPick())));
  text.focus();
}

function ideaCard(i) {
  const run = ideaRun(i);
  const say = (action, label, cls, title) => h("button", { class: "small " + (cls || ""), title, onclick: act(async () => { await api(`/api/ideas/${i.id}/${action}`, "POST", means()); }) }, label);
  const accept = (label) => say("accept", label || "Accept", "primary", i.needs === "context" ? "The next agent gets to hear it" : "An agent starts on it, and you review what it makes");
  const remove = say("delete", "Delete", "danger");
  const link = run ? h("a", { href: "#agents/" + run.id }, jobName(run)) : null;
  const failed = run && ["failed", "stopped"].includes(run.status);
  const [tag, ...buttons] = {
    thinking: () => [badge("live", "●", i.by === "agent" ? "Thinking" : "Being checked"), run ? h("button", { class: "small danger", onclick: act(async () => { await api(`/api/runs/${run.id}/stop`, "POST", {}); }) }, "Stop") : null],
    open: () => [badge("warning", "◆", "Up to you"), ...(!i.text ? [say("retry", "Try again", "primary"), remove]
      : i.needs ? [accept(), say("await", "Await"), say("refuse", "Refuse")]
        : [say("retry", "Check again", "primary"), say("change", "Have an agent do it"), say("context", "Just tell the next agent"), remove])],
    awaiting: () => [badge("info", "○", "Awaiting"), accept(), say("refuse", "Refuse")],
    noted: () => i.run ? [badge("good", "✓", "Passed on"), remove] : [badge("info", "●", "For the next agent"), say("change", "Have an agent do it now"), say("refuse", "Never mind")],
    doing: () => [run ? listBadge(run) : badge("good", "✓", "Done"), failed || run?.status === "done" ? accept("Try again") : null, over(run) || failed ? remove : null],
    refused: () => [badge("info", "✕", "Refused"), accept("Accept after all"), remove],
  }[i.status]();
  return h("article", { class: "card idea" },
    h("div", { class: "line small muted", style: "align-items:center" }, tag, h("span", { class: "grow" }, `${i.by === "agent" ? "From an agent" : "From you"}, ${ago(i.created)}`),
      i.needs && ["open", "awaiting"].includes(i.status) ? h("span", { class: "badge" }, i.needs === "change" ? "Changes the project" + (i.level ? ", " + i.level : "") : "Good to know") : null),
    h("h3", {}, i.title || (i.status === "thinking" ? "Coming up with something…" : "Nothing came out of it")),
    i.text && i.text !== i.title ? markdown(i.text) : null,
    i.why ? h("div", { class: "why" }, markdown(i.why)) : null,
    i.note ? h("p", { class: "clash" }, badge("serious", "▲", "Stuck"), " " + i.note) : null,
    i.status === "noted" && i.run && link ? h("p", { class: "small muted" }, "Taken along by ", link) : i.status === "doing" && link ? h("p", { class: "small muted" }, "See ", link) : null,
    buttons.some(Boolean) ? h("div", { class: "line" }, ...buttons) : null);
}

function brainstorming() {
  const ask = h("button", { onclick: act(async () => { await api("/api/ideas/ask", "POST", means()); }) }, "Ask for a suggestion");
  const settled = (i) => i.status === "refused" || (i.status === "noted" && i.run) || (i.status === "doing" && over(ideaRun(i)));
  const groups = [
    ["Up to you", (i) => i.status === "open"],
    ["Under way", (i) => ["thinking", "noted", "doing"].includes(i.status) && !settled(i)],
    ["Awaiting", (i) => i.status === "awaiting"],
    ["Settled", settled]];
  return [head("Brainstorming", ask, h("button", { class: "primary", onclick: ideaForm }, "Make a suggestion")),
    h("p", { class: "line small muted", style: "align-items:center;margin:0 0 20px" }, "Handled by", agentPick(), commandsPick()),
    ...(state.ideas.length ? groups.flatMap(([title, match]) => { const own = state.ideas.filter(match); return own.length ? [h("h2", {}, title), h("div", { class: "ideas" }, ...own.map(ideaCard))] : []; })
      : [card("", null, empty("Nothing here yet. Got an idea? Say it. Out of ideas? Ask an agent for one, and accept it, let it wait or refuse it. They do not take it personally."))])];
}

/* ---------- tasks ---------- */

const PRIO = { high: ["serious", "▲"], medium: ["warning", "◆"], low: ["info", "▽"] };
const prioBadge = (t) => PRIO[t.priority] ? badge(...PRIO[t.priority], t.priority) : null;
const giveToAgent = (t) => { Object.assign(ui.launch, { kind: "task", task_id: t.id, prompt: "Complete task " + t.id + ": " + t.title }); $("drawer").hidden = true; location.hash = "#agents"; };

// The task as it is on disk: it may have changed while the drawer was open.
const latest = async (t) => { await refresh(); return state.board.tasks.find((x) => x.path === t.path) || t; };
// Another task with the same number, which happens when two branches each add one.
const twin = (t) => state.board.tasks.find((x) => x.path !== t.path && x.id.toLowerCase() === t.id.toLowerCase());

function taskDrawer(t) {
  const close = drawer(
    h("p", { class: "muted small" }, `${t.id} · ${t.path}`),
    h("h1", {}, t.title),
    twin(t) ? h("p", { class: "clash" }, badge("serious", "▲", "Same number"), ` "${twin(t).title}" is called ${t.id} too. `, h("button", { class: "small", onclick: act(async () => { t = await api("/api/tasks/renumber", "POST", { path: t.path }); close(); toast("Now called " + t.id); }) }, "Give this one a new number"), ` Tasks that wait for ${t.id} will wait for the other one.`) : null,
    h("div", { class: "line", style: "margin:12px 0" },
      h("label", { class: "field" }, "Status", h("select", { value: t.status, onchange: act(async (e) => { await api("/api/tasks/" + encodeURIComponent(t.id), "PATCH", { status: e.target.value }); }) }, ...state.board.statuses.map((s) => h("option", {}, s)))),
      h("button", { class: "primary", onclick: () => giveToAgent(t) }, "Give to an agent"),
      h("button", { onclick: look(async () => { t = await latest(t); close(); taskForm(t); }) }, "Edit")),
    t.priority || t.labels.length || t.dependencies.length ? h("div", { class: "line small muted", style: "gap:6px;margin-bottom:12px;align-items:center" }, prioBadge(t), ...t.labels.map((l) => h("span", { class: "badge" }, l)), t.dependencies.length ? "Waits for " + t.dependencies.join(", ") : null) : null,
    t.checks.length ? h("ul", { class: "rows" }, ...t.checks.map((c, i) => h("li", {}, h("label", { class: "check" }, h("input", { type: "checkbox", checked: c.done, onchange: act(async () => { await api("/api/tasks/" + encodeURIComponent(t.id), "PATCH", { check: i }); }) }), c.text)))) : null,
    markdown(t.body.replace(/^\s*- \[[ xX]\] .*$/gm, "")));
}

const list = (sep) => (text) => text.split(sep).map((x) => x.trim()).filter(Boolean);
const FIELDS = { acceptance: list("\n"), labels: list(","), dependencies: list(",") };

// One form for new and existing tasks. An edit sends only the fields that were
// changed, so it leaves alone what an agent did to the others meanwhile.
function taskForm(t) {
  const f = {
    title: h("input", { required: true, value: t?.title }),
    ...(t ? { body: h("textarea", { rows: 14, class: "mono", value: t.body }) }
      : { description: h("textarea", { rows: 5 }), acceptance: h("textarea", { rows: 4, placeholder: "One per line" }) }),
    priority: h("select", { value: t?.priority || "" }, ...["", "low", "medium", "high"].map((p) => h("option", { value: p }, p || "none"))),
    labels: h("input", { value: t?.labels.join(", "), placeholder: "Separated by commas" }),
    dependencies: h("input", { value: t?.dependencies.join(", "), placeholder: "Task ids, separated by commas" }),
  };
  const labels = { title: "Title", body: "Description and checklist, in Markdown", description: "Description", acceptance: "Acceptance criteria", priority: "Priority", labels: "Labels", dependencies: "Waits for" };
  const before = t ? Object.fromEntries(Object.entries(f).map(([k, el]) => [k, el.value])) : {};
  const close = drawer(h("h1", {}, t ? "Edit " + t.id : "New task"), h("form", { class: "form", onsubmit: act(async () => {
    const input = Object.fromEntries(Object.entries(f).filter(([k, el]) => el.value !== before[k]).map(([k, el]) => [k, FIELDS[k] ? FIELDS[k](el.value) : el.value]));
    if (!t) await api("/api/tasks", "POST", input);
    else if (Object.keys(input).length) t = await api("/api/tasks/" + encodeURIComponent(t.id), "PATCH", { ...input, version: t.version });
    close();
    if (t) taskDrawer(t);
  }) }, ...Object.entries(f).map(([k, el]) => h("label", { class: "field" }, labels[k], el)),
    h("div", { class: "line" }, h("button", { class: "primary" }, t ? "Save" : "Create task"), t ? h("button", { type: "button", onclick: look(async () => { t = await latest(t); close(); taskDrawer(t); }) }, "Cancel") : null)));
  f.title.focus();
}

function tasks() {
  const columns = state.board.statuses.map((s) => {
    const items = state.board.tasks.filter((t) => t.status === s);
    return h("div", { class: "col",
      ondragover: (e) => { e.preventDefault(); e.currentTarget.classList.add("over"); },
      ondragleave: (e) => e.currentTarget.classList.remove("over"),
      ondrop: act(async (e) => { const id = e.dataTransfer.getData("text/plain"); await api("/api/tasks/" + encodeURIComponent(id), "PATCH", { status: s }); }) },
      h("h2", {}, s, h("span", { class: "muted" }, String(items.length))),
      ...items.map((t) => h("button", { class: "task", draggable: "true", ondragstart: (e) => e.dataTransfer.setData("text/plain", t.id), onclick: () => taskDrawer(t) },
        h("div", {}, t.title),
        h("div", { class: "line small muted", style: "gap:6px;margin-top:6px;align-items:center" }, h("span", {}, t.id), prioBadge(t), t.checks.length ? `${t.checks.filter((c) => c.done).length}/${t.checks.length}` : null, ...t.labels.map((l) => h("span", { class: "badge" }, l))))));
  });
  return [head("Tasks", h("span", { class: "muted small" }, state.board.dir + "/tasks/*.md"), h("button", { class: "primary", onclick: () => taskForm() }, "New task")), h("div", { class: "board" }, ...columns)];
}

/* ---------- docs ---------- */

function docs() {
  const view = card("", null, empty("Pick a document."));
  const show = async () => {
    if (!ui.doc) ui.doc = state.docs[0] ? { path: state.docs[0].path } : null;
    if (!ui.doc) return;
    try {
      const d = await api("/api/doc?path=" + encodeURIComponent(ui.doc.path));
      const edit = () => {
        ui.editing = true;
        const ta = h("textarea", { rows: 28, class: "mono", value: d.content });
        view.replaceChildren(h("div", { class: "line", style: "margin-bottom:10px" }, h("strong", { class: "grow" }, d.path),
          h("button", { onclick: () => { ui.editing = false; show(); } }, "Cancel"),
          h("button", { class: "primary", onclick: act(async () => { await api("/api/doc", "PUT", { path: d.path, content: ta.value, version: d.version }); ui.editing = false; toast("Saved " + d.path); }) }, "Save")), ta);
      };
      view.replaceChildren(h("div", { class: "line", style: "margin-bottom:10px" }, h("span", { class: "grow muted small" }, d.path), h("button", { onclick: edit }, "Edit")), markdown(d.content));
    } catch (e) { view.replaceChildren(empty(e.message)); }
  };
  const list = h("ul", { class: "rows" }, ...state.docs.map((d) => h("li", { class: "click", "aria-current": ui.doc?.path === d.path, onclick: (e) => { ui.doc = { path: d.path }; ui.editing = false; for (const li of list.children) li.removeAttribute("aria-current"); e.currentTarget.setAttribute("aria-current", "true"); show(); } },
    h("span", { class: "grow", title: d.path }, d.title, h("div", { class: "muted small" }, d.path)), h("span", { class: "badge" }, d.kind))));
  show();
  const writeDocs = (kind, prompt) => () => { Object.assign(ui.launch, { kind, prompt, task_id: "" }); location.hash = "#agents"; };
  return [head("Plans and docs", h("button", { onclick: writeDocs("verify-docs", "") }, "Verify against the code"), h("button", { onclick: writeDocs("write-docs", "Update the documentation so it matches the code.") }, "Update docs")),
    h("div", { class: "split" }, card("", null, state.docs.length ? h("div", { class: "scroll" }, list) : empty("No Markdown files yet.")), view)];
}

/* ---------- agents ---------- */

function launcher() {
  const l = ui.launch;
  const kind = state.kinds.find((k) => k.id === l.kind) || state.kinds[0];
  const bind = (key, prop = "value") => (e) => { l[key] = e.target[prop]; };
  const about = h("p", { class: "muted small" }, kind.about);
  return h("form", { class: "form", onsubmit: act(async () => {
    const run = await api("/api/runs", "POST", { kind: l.kind, ...means(), prompt: l.prompt, task_id: l.kind === "task" ? l.task_id : "", level: l.level, budget_usd: Number(l.budget) || 0 });
    Object.assign(l, { prompt: "", task_id: "", level: "" });
    ui.run = run.id;
    location.hash = "#agents/" + run.id;
  }) },
    h("div", { class: "line" },
      h("label", { class: "field" }, "Job type", h("select", { value: l.kind, onchange: (e) => { l.kind = e.target.value; about.textContent = state.kinds.find((k) => k.id === l.kind).about; } }, ...state.kinds.filter((k) => !k.hidden).map((k) => h("option", { value: k.id }, k.name)))),
      h("label", { class: "field" }, "Agent", agentPick()),
      h("label", { class: "field" }, "Task", h("select", { value: l.task_id, onchange: bind("task_id") }, h("option", { value: "" }, "none"), ...state.board.tasks.filter((t) => !isDone(t)).map((t) => h("option", { value: t.id }, `${t.id} ${t.title.slice(0, 40)}`))))),
    about,
    h("textarea", { rows: 4, placeholder: "Describe the job", "aria-label": "Job", value: l.prompt, oninput: bind("prompt") }),
    h("div", { class: "line", style: "align-items:center" },
      commandsPick(),
      h("select", { "aria-label": "How hard it is", title: "Picks the model. The cheapest one that can do the job is the right one.", value: l.level, onchange: bind("level") }, h("option", { value: "" }, "Let styr pick the model"), ...Object.entries(LEVELS).map(([id, [name]]) => h("option", { value: id }, name + (modelAt(id) ? ", " + modelAt(id) : "")))),
      h("input", { placeholder: "Or a model of your own", "aria-label": "Model", value: l.model, oninput: bind("model") }),
      h("input", { placeholder: "Budget USD", "aria-label": "Budget in USD", type: "number", min: "0", step: "0.5", value: l.budget, oninput: bind("budget"), style: "width:130px" }),
      h("button", { class: "primary" }, "Start agent")));
}

function conflictNotes(run) {
  const names = (c) => c.files.flatMap((f, i) => [i ? ", " : null, h("code", {}, f)]);
  const files = (c) => c.files.length ? [" in ", ...names(c)] : [];
  const link = (r) => h("a", { href: "#agents/" + r.id }, jobName(r));
  const again = redo(run), old = state.runs.find((r) => r.id === run.redoes);
  if (again) return [h("p", { class: "clash" }, listBadge(run), again.status === "running" ? " An agent is putting this on top of " : " There is a version of this on top of ", state.branch, ": ", link(again), again.status === "running" ? "." : ". Merge that one instead.")];
  const second = old && clash(old)?.files.length && run.status === "review" ? h("p", { class: "clash" }, badge("info", "↻", "Redo"), " Read these extra carefully, they clashed the first time: ", ...names(clash(old)), ".") : null;
  return [second, ...(run.conflicts || []).map((c) => {
    const other = state.runs.find((r) => r.id === c.with);
    if (c.with && !other) return null;
    return h("p", { class: "clash" }, ...(other
      ? [badge("warning", "◆", "Overlap"), " Clashes with ", link(other), ...files(c), ". Whichever you merge last will conflict."]
      : [badge("serious", "▲", "Conflict"), ` Clashes with ${state.branch}`, ...files(c), ". An agent can redo it on top of ", state.branch, ", or you merge ", h("code", {}, run.branch), " by hand."]));
  })].filter(Boolean);
}

const fails = (r) => !!r.tested?.ended && !r.tested.ok;

function testNotes(run) {
  const t = run.tested;
  const what = h("code", {}, t.command);
  if (run.status === "testing") return [h("p", { class: "clash" }, badge("live", "●", "Testing"), " Trying it together with ", state.branch, ": ", what, ". It goes in by itself if they pass.")];
  return [h("p", { class: "clash" }, t.ok ? badge("good", "✓", "Tests passed") : badge("critical", "✕", "Tests failed"), " ", what, ` together with ${t.head.slice(0, 7)}, in ${t.image}, ${t.ended - t.started} s`),
    t.ok ? null : h("pre", { class: "scroll", style: "margin-bottom:14px" }, t.text)].filter(Boolean);
}

function testsDrawer() {
  const now = state.tests || state.suggested;
  const f = {
    image: h("input", { class: "mono", value: now.image, placeholder: "docker.io/library/node:24" }),
    command: h("textarea", { class: "mono", rows: 3, required: true, value: now.command, placeholder: "npm ci && npm test" }),
    network: h("select", { value: now.network ? "yes" : "" }, h("option", { value: "" }, "No network"), h("option", { value: "yes" }, "May download packages")),
  };
  const save = (input) => act(async () => { await api("/api/tests", "PUT", input()); close(); });
  const close = drawer(h("h1", {}, "Test before merging"),
    h("p", { class: "muted" }, "When you merge a run, styr first puts it together with your branch in a separate copy and runs this there, in a Podman container. It only goes in if this passes."),
    h("form", { class: "form", onsubmit: save(() => ({ image: f.image.value, command: f.command.value, network: !!f.network.value })) },
      h("label", { class: "field" }, "Image", f.image), h("label", { class: "field" }, "Command", f.command), h("label", { class: "field" }, "Network", f.network),
      !state.tests && now.command ? h("p", { class: "muted small" }, "This is a guess from the files in your project. Every test starts from scratch, so it has to install what it needs.") : null,
      h("div", { class: "line" }, h("button", { class: "primary" }, "Save"), state.tests ? h("button", { type: "button", onclick: save(() => ({ image: "", command: "", network: false })) }, "Stop testing") : null)));
}

// Which model each level gets, and how they have been doing here.
const modelsDrawer = look(async () => {
  const { routes, scores } = await api("/api/models");
  const id = runner(), own = routes[id] || {};
  const f = Object.fromEntries(Object.keys(LEVELS).map((level) => [level, {
    model: h("input", { class: "mono", "aria-label": LEVELS[level][0] + " model", placeholder: "Its own default", value: own[level]?.model || "" }),
    effort: id === "claude" ? h("select", { "aria-label": LEVELS[level][0] + " effort", value: own[level]?.effort || "" }, ...["", "low", "medium", "high", "xhigh", "max"].map((e) => h("option", { value: e }, e ? e + " effort" : "its own effort"))) : null,
  }]));
  const save = (levels) => act(async () => { await api("/api/models", "PUT", { runner: id, levels: levels() }); close(); });
  const did = (level) => {
    const own = scores.filter((s) => s.runner === id && s.level === level);
    return own.length ? own.map((s) => h("div", { class: "small muted" }, `${s.model || "Its own default"}: ${s.merged} merged, ${s.failed} failed the tests, ${s.discarded} discarded${s.cost_usd && s.merged ? `, $${(s.cost_usd / s.merged).toFixed(2)} each` : ""}`)) : null;
  };
  const close = modal(h("h1", {}, "Models for " + runnerName(id)),
    h("p", { class: "muted" }, "Whoever finds a job says how hard it is, and that picks the model. If the tests fail, the next try is one level up. A model you fill in yourself always wins."),
    h("form", { class: "form", onsubmit: save(() => Object.fromEntries(Object.entries(f).map(([level, x]) => [level, { model: x.model.value.trim(), effort: x.effort?.value || "" }]))) },
      ...Object.entries(LEVELS).map(([level, [name, about]]) => h("div", { class: "level" }, h("div", {}, h("strong", {}, name), h("div", { class: "small muted" }, about)), h("div", { class: "line" }, f[level].model, f[level].effort), did(level))),
      h("div", { class: "line" }, h("button", { class: "primary" }, "Save"), h("button", { type: "button", onclick: save(() => ({})) }, "Back to the defaults"))));
});

function runDetail(id) {
  const box = card("", null, empty("Loading run…"));
  const log = h("div", { class: "log mono" });
  const top = h("div"), bottom = h("div");
  let from = 0, status = "";
  const tick = async () => {
    if (!box.isConnected && from) return;
    try {
      const { run, events } = await api(`/api/runs/${id}?from=${from}`);
      from += events.length;
      const stick = log.scrollTop + log.clientHeight >= log.scrollHeight - 30;
      log.append(...events.map((e) => h("div", { class: e.type }, (e.type === "tool" ? "→ " : "") + e.text)));
      if (stick) log.scrollTop = log.scrollHeight;
      if (["running", "testing"].includes(status) && run.status !== status) refresh(false).catch(() => {});
      if (run.status !== status) {
        status = run.status;
        const known = state.runs.find((r) => r.id === id) || run;
        const button = (label, action, cls, confirmText) => h("button", { class: cls, onclick: act(async () => { if (confirmText && !confirm(confirmText)) return; const out = await api(`/api/runs/${id}/${action}`, "POST", {}); if (action === "redo") { ui.run = out.id; location.hash = "#agents/" + out.id; } else if (action === "discard") { ui.run = null; location.hash = "#agents"; } else render(); }) }, label);
        top.replaceChildren(h("div", { class: "line", style: "align-items:center;margin-bottom:10px" }, runBadge(run.status), h("strong", { class: "grow" }, jobName(run)),
          busy(run) ? button("Stop", "stop", "danger") : null,
          waiting(run) && clash(known) ? button("Redo on " + state.branch, "redo", "primary") : null,
          waiting(run) && !clash(known) && fails(run) ? [button("Have an agent fix it", "redo", "primary"), state.tests ? button("Test again and merge", "merge") : null, button("Merge anyway", "merge-untested", "", "The tests did not pass. Merge it anyway?")] : null,
          waiting(run) && !clash(known) && !fails(run) ? button((state.tests ? "Test and merge into " : "Merge into ") + state.branch, "merge", "primary") : null,
          !busy(run) ? button("Discard", "discard", "danger", "Delete this run, its branch and its log?") : null),
          h("p", { class: "muted small" }, `${run.kind} · ${run.runner}${run.used ? " " + run.used : ""}${run.level ? " · " + run.level : ""}${run.shift ? " · autonomy" : ""} · started ${ago(run.started)}${run.cost_usd ? ` · $${run.cost_usd.toFixed(2)}` : ""}${run.branch ? " · " + run.branch : ""}${run.note ? " · " + run.note : ""}`),
          ...conflictNotes(known),
          ...(run.tested && (run.status === "testing" || run.tested.ended) ? testNotes(run) : []));
        const kids = [];
        if (run.plan) kids.push(h("h2", { style: "margin-top:16px" }, "Proposed jobs"), h("p", {}, run.plan.summary), h("ul", { class: "rows" }, ...run.plan.jobs.map((j) => h("li", {}, h("span", { class: "badge" }, j.kind), j.level ? h("span", { class: "badge" }, j.level) : null, h("span", { class: "grow", title: j.prompt }, j.title, h("div", { class: "muted small" }, j.why), j.files?.length ? h("div", { class: "muted small mono" }, j.files.join(", ")) : null),
          h("button", { class: "small", onclick: act(async () => { await api("/api/tasks", "POST", { title: j.title, description: j.prompt }); toast("Added to the board"); }) }, "Add task"),
          h("button", { class: "small", onclick: () => { Object.assign(ui.launch, { kind: j.kind, prompt: j.prompt, task_id: j.task_id || "", level: j.level || "" }); ui.run = null; location.hash = "#agents"; } }, "Prepare run")))));
        else if (run.result) kids.push(h("h2", { style: "margin-top:16px" }, "Result"), markdown(run.result));
        if (["review", "blocked", "testing"].includes(run.status)) {
          const { text } = await api(`/api/runs/${id}/diff`);
          kids.push(h("h2", { style: "margin-top:16px" }, "Changes"), diffView(text));
        }
        bottom.replaceChildren(...kids);
      }
      box.replaceChildren(top, log, bottom);
      if (busy(run)) setTimeout(tick, 1000);
    } catch (e) { box.replaceChildren(empty(e.message)); }
  };
  tick();
  return box;
}

function agents() {
  const id = location.hash.split("/")[1] || ui.run;
  const exists = state.runs.some((r) => r.id === id);
  const coordinate = h("button", { onclick: act(async () => { const run = await api("/api/runs", "POST", { kind: "coordinator", runner: runner(), prompt: "", commands: false }); ui.run = run.id; location.hash = "#agents/" + run.id; }) }, "Ask the coordinator what is next");
  return [head("Agents", h("button", { onclick: modelsDrawer }, "Models"), h("button", { onclick: testsDrawer }, state.tests ? "Tests before merging: on" : "Test before merging"), coordinate),
    h("div", { class: "grid" },
      card("c7", "Start a job", launcher()),
      card("c5", "Runs", state.runs.length ? h("div", { class: "scroll" }, h("ul", { class: "rows" }, ...state.runs.map((r) => h("li", { class: "click", "aria-current": r.id === id, onclick: () => { ui.run = r.id; location.hash = "#agents/" + r.id; } }, listBadge(r), h("span", { class: "grow" }, jobName(r)), h("span", { class: "muted small" }, ago(r.started)))))) : empty("Each agent works on its own branch. You review the diff before anything reaches your files.")),
      exists ? h("div", { class: "c12" }, runDetail(id)) : null)];
}

/* ---------- autonomy ---------- */

// A row of lamps: what is used, what is handed over, and what is left.
const digi = (lamps, used, until = used) => h("span", { class: "digi", role: "img", "aria-label": `${Math.round(used)}% used${until > used ? `, handed over up to ${Math.round(until)}%` : ""}` },
  ...Array.from({ length: lamps }, (_, i) => { const at = ((i + 0.5) / lamps) * 100; return h("i", { class: at < used || (used > 0 && !i) ? "on" : at < until ? "given" : null }); }));
const clock = (sec) => { const d = new Date(sec * 1000); return d.toLocaleString(undefined, { ...(d.toDateString() === new Date().toDateString() ? {} : { weekday: "short" }), hour: "2-digit", minute: "2-digit" }); };
const until = (sec) => { const m = Math.max(0, Math.round((sec * 1000 - Date.now()) / 60000)); return m < 60 ? `${m} min` : m < 2880 ? `${Math.floor(m / 60)} h ${m % 60} min` : `${Math.round(m / 1440)} days`; };
const LIMITS = { session: "This session", weekly_all: "This week", weekly_scoped: "This week, one model" };
const runnerName = (id) => state.runners.find((r) => r.id === id)?.name || id;
const onShift = () => state.shift?.status === "working";

async function checkUsage(fresh) {
  if (!state || state.waiting || !state.metered.length) return;
  ui.asked = true;
  ui.usage = await api("/api/usage" + (fresh ? "?fresh=1" : ""));
  if (starting()) return;
  statusBar();
  const a = document.activeElement;
  if (page() === "autonomy" && !($("main").contains(a) && ["INPUT", "SELECT"].includes(a.tagName))) render();
}

function shiftCard(u) {
  const s = state.shift, l = u.limits[0];
  if (onShift()) {
    const jobs = s.runs.map((id) => state.runs.find((r) => r.id === id)).filter(Boolean);
    const planning = state.runs.some((r) => r.shift && r.kind === "coordinator" && r.status === "running");
    return card("c7 shift", `${runnerName(s.runner)} is working by itself`,
      digi(48, s.used, s.until),
      h("p", {}, `${Math.round(s.used)}% used. It stops at ${Math.round(s.until)}%`, s.resets ? `, or in ${until(s.resets)} when your plan starts over.` : "."),
      jobs.length || planning ? null : empty("Getting started…"),
      planning ? h("p", { class: "clash" }, badge("live", "●", "Coordinator"), " Looking for the next jobs.") : null,
      jobs.length ? runList(jobs.reverse()) : null,
      h("div", { class: "line", style: "margin-top:16px" }, h("button", { class: "danger", onclick: act(async () => { await api("/api/shift/stop", "POST", {}); }) }, "Stop working")));
  }
  const stops = (share) => Math.min(l.percent + ((100 - l.percent) * share) / 100, u.extra ? 95 : 100);
  const lamps = h("div"), words = h("p"), number = h("output", { class: "n" });
  const show = () => {
    lamps.replaceChildren(digi(48, l.percent, stops(ui.share)));
    number.textContent = ui.share + "%";
    words.textContent = `${Math.round(100 - l.percent)}% is left. With ${ui.share}% of that handed over, it works until ${Math.round(stops(ui.share))}% is used${l.resets_at ? `, or until ${clock(l.resets_at)} when your plan starts over` : ""}.`;
  };
  const slider = h("input", { type: "range", min: 5, max: 100, step: 5, "aria-label": "How much of what is left to hand over", value: ui.share, oninput: (e) => { ui.share = Number(e.target.value); show(); } });
  show();
  const how = { reached: "It used what you handed over", reset: "Paused, because your plan started over", idle: "It ran out of useful things to do", halted: "Stopped", broken: "It could not go on" };
  const last = s ? s.runs.map((id) => state.runs.find((r) => r.id === id)).filter(Boolean) : [];
  return card("c7 shift", "Hand over some of your usage", lamps,
    h("div", { class: "share" }, slider, number), words,
    h("div", { class: "line", style: "margin:16px 0" },
      h("button", { class: "primary", onclick: act(async () => { await api("/api/shift", "POST", { ...means(), runner: u.runner, share: ui.share }); }) }, "Start working"), commandsPick(),
      h("input", { placeholder: "One model for everything", title: "Leave it empty and every job gets the cheapest model that can do it.", "aria-label": "Model", value: ui.launch.model, oninput: (e) => { ui.launch.model = e.target.value; } })),
    h("ul", { class: "fine muted" },
      h("li", {}, "A coordinator finds the jobs and says how hard each one is. Up to three agents do them at the same time, on the cheapest model that can."),
      h("li", {}, "Nothing goes in without you. Everything they make waits for your review."),
      h("li", {}, "What you use yourself counts too. The numbers come in once a minute, so it can end up a little over."),
      u.extra ? h("li", {}, "You have paid extra usage turned on, so it stops at 95% to stay clear of that.") : null),
    s ? [h("h2", { style: "margin-top:24px" }, "Last time"), h("p", {}, `${how[s.status] || s.status}, at ${Math.round(s.used)}%, ${ago(s.ended || s.started)}.${s.note ? " " + s.note[0].toUpperCase() + s.note.slice(1) + "." : ""}`), last.length ? runList(last.reverse()) : null] : null);
}

function autonomy() {
  const title = head("Autonomy", state.metered.length ? h("button", { onclick: act(() => checkUsage(true), false) }, "Check the usage now") : null);
  if (!state.metered.length) return [title, card("", "Nothing to hand over yet", empty("This needs an agent that can tell how much of your plan is used. Claude Code can, when it is logged in with a subscription."))];
  const u = ui.usage.find((x) => x.runner === (onShift() ? state.shift.runner : runner())) || ui.usage[0];
  if (!u) return [title, card("", null, empty("Asking how much of your plan is used…"))];
  const pick = ui.usage.length > 1 && !onShift() ? h("p", { class: "line small muted", style: "align-items:center;margin:0 0 20px" }, "Agent", h("select", { "aria-label": "Agent", value: u.runner, onchange: (e) => { ui.launch.runner = e.target.value; e.target.blur(); render(); } }, ...ui.usage.map((x) => h("option", { value: x.runner }, runnerName(x.runner))))) : null;
  return [title, pick, h("div", { class: "grid" },
    u.limits.length ? shiftCard(u) : card("c7", "No numbers", h("p", {}, u.problem)),
    card("c5", "Your plan",
      u.limits.length ? h("ul", { class: "rows plan" }, ...u.limits.map((l) => h("li", {}, h("span", { class: "grow" }, LIMITS[l.kind] || l.kind, h("div", { class: "muted small" }, l.resets_at ? `Starts over ${clock(l.resets_at)}, in ${until(l.resets_at)}` : "Not in use")), digi(16, l.percent), h("strong", {}, Math.round(l.percent) + "%")))) : empty("Nothing known yet."),
      u.problem && u.limits.length ? h("p", { class: "clash" }, badge("warning", "◆", "Old numbers"), " " + u.problem) : null,
      u.checked ? h("p", { class: "muted small", style: "margin-bottom:0" }, `${runnerName(u.runner)} said so ${ago(u.checked)}.`) : null))];
}

/* ---------- status bar ---------- */

// Each of these is one thing at the bottom of the window. Add more here.
const STATUS_BAR = [
  () => ui.usage.filter((u) => u.limits.length).map((u) => {
    const l = u.limits[0], s = onShift() && state.shift.runner === u.runner ? state.shift : null;
    const used = s ? s.used : l.percent;
    return h("a", { href: "#autonomy", title: u.limits.map((x) => `${LIMITS[x.kind] || x.kind}: ${Math.round(x.percent)}% used`).join("\n") }, runnerName(u.runner), digi(24, used, s?.until), h("strong", {}, Math.round(used) + "%"), l.resets_at ? h("span", { class: "muted wide-only" }, "starts over " + clock(l.resets_at)) : null);
  }),
  () => onShift() ? h("a", { href: "#autonomy" }, badge("live", "●", `Working by itself until ${Math.round(state.shift.until)}%`)) : null,
  () => h("span", { class: "muted end wide-only" }, `styr ${state.version}, serving ${state.path}`),
];

function statusBar() { $("status").replaceChildren(...STATUS_BAR.flatMap((f) => f()).filter(Boolean)); }

/* ---------- changelog, commits ---------- */

function changelog() {
  if (!state.changelog) return [head("Changelog"), card("", null, empty("No CHANGELOG.md found. Set up the project from the overview to add one."))];
  return [head("Changelog", h("button", { onclick: () => { ui.doc = { path: state.changelog }; location.hash = "#docs"; } }, "Edit " + state.changelog)),
    h("div", { class: "grid" }, ...state.releases.map((r) => card("c12", null, h("h3", {}, r.version, h("span", { class: "muted small" }, r.date ? "  " + r.date : "")),
      ...Object.entries(r.groups).map(([g, items]) => h("div", { style: "margin-top:10px" }, h("span", { class: "badge" }, g), markdown(items.map((i) => "- " + i).join("\n")))))))];
}

function commitList(commits) {
  if (!commits.length) return empty("No commits yet.");
  return h("ul", { class: "rows" }, ...commits.map((c) => h("li", { class: "click", onclick: async () => { try { const { text } = await api("/api/commit/" + c.hash); drawer(h("h3", {}, c.subject), diffView(text)); } catch (e) { toast(e.message); } } },
    h("code", { class: "muted" }, c.short), h("span", { class: "grow" }, c.subject), h("span", { class: "muted small" }, `+${c.added} −${c.deleted}`), h("span", { class: "muted small" }, ago(c.time)))));
}

function commits() {
  return [head("Commits", h("span", { class: "muted small" }, "last " + state.commits.length)),
    h("div", { class: "grid" }, state.dirty.length ? card("c12", "Uncommitted", h("pre", { class: "scroll" }, state.dirty.join("\n"))) : null, card("c12", null, commitList(state.commits)))];
}

/* ---------- guard ---------- */

function guardPage() {
  const results = h("div", {}, empty("Scanning…"));
  const termsBox = h("div"), allowsBox = h("div"), hookBox = h("div");
  const scan = async () => {
    const { findings } = await api("/api/guard/findings?mode=" + ui.findMode);
    const resolve = (f, action, label, cls) => h("button", { class: "small " + (cls || ""), onclick: act(async () => { await api("/api/guard/resolve", "POST", { id: f.id, mode: ui.findMode, action }); await load(); }) }, label);
    results.replaceChildren(findings.length ? h("ul", { class: "rows" }, ...findings.map((f) => h("li", { style: "flex-wrap:wrap" }, badge("critical", "⛔", f.label), h("span", { class: "grow mono" }, f.line ? `${f.path}:${f.line}` : "file name", h("div", { class: "muted", style: "white-space:pre-wrap" }, f.excerpt)),
      resolve(f, "allow", "Allow line"), resolve(f, "allow-file", "Allow in file"), f.line ? resolve(f, "mask", "Mask") : null, f.line ? resolve(f, "remove", "Remove", "danger") : null, f.line ? resolve(f, "remove-line", "Remove line", "danger") : null)))
      : h("p", {}, badge("good", "✓", "Clean"), h("span", { class: "muted" }, ui.findMode === "staged" ? "  Nothing private in the staged changes." : "  Nothing private in the project files.")));
  };
  const load = async () => {
    const g = await api("/api/guard");
    hookBox.replaceChildren(g.hooks.missing.length
      ? h("div", { class: "line", style: "align-items:center" }, badge("serious", "▲", "Not installed: " + g.hooks.missing.join(", ")), h("button", { class: "primary", onclick: act(async () => { await api("/api/guard/install", "POST", {}); await load(); }) }, "Install hooks"))
      : badge("good", "✓", "Hooks installed: " + g.hooks.installed.join(", ")));
    const own = g.terms.filter((t) => t.scope !== "builtin");
    termsBox.replaceChildren(own.length ? h("ul", { class: "rows" }, ...own.map((t) => h("li", {}, h("span", { class: "grow" }, t.label), h("span", { class: "badge" }, t.kind), h("span", { class: "badge" }, t.scope === "env" ? t.from : t.scope),
      t.scope === "env" ? null : h("button", { class: "small danger", onclick: act(async () => { if (!confirm(`Stop guarding "${t.label}"?`)) return; await api("/api/guard/terms/" + encodeURIComponent(t.id), "DELETE"); await load(); }) }, "Delete")))) : empty("No terms of your own yet."),
      h("p", { class: "muted small" }, `Plus ${g.terms.length - own.length} built-in credential formats. Values are stored in ${g.path} and are never sent to this page.`));
    allowsBox.replaceChildren(g.allows.length ? h("ul", { class: "rows" }, ...g.allows.map((a) => h("li", {}, h("span", { class: "grow" }, `${a.label} in ${a.path}`), h("span", { class: "badge" }, a.scope), h("button", { class: "small", onclick: act(async () => { await api("/api/guard/allows/" + a.key, "DELETE"); await load(); }) }, "Revoke")))) : empty("No exceptions."));
    await scan();
  };
  const f = { value: h("input", { type: "password", autocomplete: "off", required: true }), label: h("input", { placeholder: "e.g. client-name" }), regex: h("input", { type: "checkbox" }), word: h("input", { type: "checkbox" }), global: h("input", { type: "checkbox" }) };
  load().catch((e) => toast(e.message));
  return [head("Guard", hookBox),
    h("div", { class: "grid" },
      card("c12", "Findings", h("div", { class: "line", style: "margin-bottom:8px" },
        h("select", { "aria-label": "What to scan", value: ui.findMode, onchange: (e) => { ui.findMode = e.target.value; scan().catch((x) => toast(x.message)); } }, h("option", { value: "staged" }, "Staged changes"), h("option", { value: "all" }, "Whole project")),
        h("button", { onclick: look(scan) }, "Scan again")), results),
      card("c6", "Add a private term", h("form", { class: "form", onsubmit: act(async () => { await api("/api/guard/terms", "POST", { value: f.value.value, label: f.label.value, regex: f.regex.checked, whole_word: f.word.checked, global: f.global.checked }); f.value.value = f.label.value = ""; await load(); }) },
        h("label", { class: "field" }, "Term", f.value), h("label", { class: "field" }, "Label (this is what appears in messages)", f.label),
        h("div", { class: "line" }, h("label", { class: "check" }, f.regex, "Regular expression"), h("label", { class: "check" }, f.word, "Whole word"), h("label", { class: "check" }, f.global, "All my projects")),
        h("div", {}, h("button", { class: "primary" }, "Guard this term")))),
      card("c6", "Guarded terms", termsBox),
      card("c12", "Exceptions you allowed", allowsBox))];
}

/* ---------- supply chain ---------- */

function download(name, text, type) {
  const url = URL.createObjectURL(new Blob([text], { type }));
  h("a", { href: url, download: name }).click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function supply() {
  const comps = h("div", {}, empty("Reading manifests…"));
  const audit = h("div", { id: "audit" }, empty("Local checks: tracked secrets, container and CI settings, pinning and private terms."));
  const langs = h("div");
  if (ui.audit) audit.replaceChildren(ui.audit());
  // Looked up again: the page may have been redrawn while a check was running.
  const show = () => document.getElementById("audit")?.replaceChildren(ui.audit());
  api("/api/supply").then(({ inventory, languages }) => {
    const total = languages.reduce((a, l) => a + l.lines, 0) || 1;
    langs.replaceChildren(languages.length ? h("ul", { class: "rows" }, ...languages.slice(0, 8).map((l) => h("li", {}, h("span", { class: "grow" }, l.name), h("span", { class: "muted small" }, l.lines.toLocaleString() + " lines"), h("div", { class: "meter mini", style: "width:120px;margin:0" }, h("i", { style: `width:${(l.lines / total) * 100}%` }))))) : empty("No source files yet."));
    comps.replaceChildren(
      ...inventory.gaps.map((g) => h("p", {}, badge("warning", "◆", "Incomplete"), " " + g)),
      inventory.components.length ? h("div", { class: "scroll" }, h("table", { class: "data" }, h("tr", {}, ...["Package", "Version", "Licence", "From"].map((t) => h("th", {}, t))), ...inventory.components.map((c) => h("tr", {}, h("td", {}, c.name), h("td", { class: "mono" }, c.version), h("td", {}, c.license || "not recorded"), h("td", { class: "muted" }, c.source))))) : empty("No third party dependencies found."));
  }).catch((e) => toast(e.message));
  const list = (issues) => issues.length ? h("ul", { class: "rows" }, ...issues.map((i) => h("li", { style: "flex-wrap:wrap" }, badge(i.severity, i.severity === "critical" ? "⛔" : i.severity === "serious" ? "▲" : "◆", i.severity), h("span", { class: "grow", style: "white-space:normal" }, i.title, h("div", { class: "muted small" }, [i.where, i.fix].filter(Boolean).join(" · ")))))) : h("p", {}, badge("good", "✓", "No findings from the local checks"));
  const vulnList = (r) => r.vulns.length ? h("ul", { class: "rows" }, ...r.vulns.map((v) => h("li", {}, badge("serious", "▲", v.id), h("span", { class: "grow mono" }, v.package), h("a", { href: "https://osv.dev/vulnerability/" + encodeURIComponent(v.id), target: "_blank", rel: "noopener noreferrer" }, "details")))) : h("p", {}, badge("good", "✓", `No known vulnerabilities in ${r.checked} components`));
  return [head("Supply chain",
      h("button", { onclick: look(async () => download("sbom.cdx.json", JSON.stringify(await api("/api/sbom"), null, 2), "application/json")) }, "Download SBOM"),
      h("button", { onclick: look(async () => download("FACTSHEET.md", (await api("/api/facts")).markdown, "text/markdown")) }, "Download fact sheet")),
    h("div", { class: "grid" },
      card("c7", "Security checks", h("div", { class: "line", style: "margin-bottom:8px" },
        h("button", { class: "primary", onclick: look(async () => { const { issues } = await api("/api/audit", "POST", {}); ui.audit = () => list(issues); show(); }) }, "Run local checks"),
        h("button", { onclick: look(async () => { if (!confirm("This sends your dependency names and versions to osv.dev. Continue?")) return; const r = await api("/api/vulns", "POST", {}); ui.audit = () => vulnList(r); show(); }) }, "Check osv.dev"),
        h("button", { onclick: () => { Object.assign(ui.launch, { kind: "security-audit", prompt: "", task_id: "" }); location.hash = "#agents"; } }, "Agent code audit")), audit),
      card("c5", "Languages", langs),
      card("c12", "Components", comps))];
}

/* ---------- shell ---------- */

const PAGES = { overview: ["Overview", overview], tasks: ["Tasks", tasks], brainstorming: ["Brainstorming", brainstorming], docs: ["Plans and docs", docs], agents: ["Agents", agents], autonomy: ["Autonomy", autonomy], changelog: ["Changelog", changelog], commits: ["Commits", commits], guard: ["Guard", guardPage], supply: ["Supply chain", supply] };
const page = () => { const p = location.hash.slice(1).split("/")[0]; return p === "start" || PAGES[p] ? p : "overview"; };
const starting = () => state.waiting || page() === "start" || (state.fresh && !ui.skipped && !state.runs.length);
// Sections that have nothing to show yet stay under "More".
const useful = { changelog: () => state.releases.some((r) => r.date) || state.releases.flatMap((r) => Object.values(r.groups).flat()).length > 1, commits: () => state.commits.length > 0, supply: () => state.code };

function chrome() {
  $("pname").textContent = state.name;
  $("pbranch").textContent = state.branch;
  document.title = state.name + " · styr";
  const count = { brainstorming: state.ideas.filter((i) => i.status === "open").length, tasks: state.board.tasks.filter((t) => !isDone(t)).length, agents: state.runs.filter((r) => busy(r) || waiting(r)).length, guard: state.staged_findings };
  const shown = Object.entries(PAGES).filter(([id]) => ui.more || page() === id || !useful[id] || useful[id]());
  const rest = Object.keys(PAGES).length - shown.length;
  $("nav").replaceChildren(...shown.map(([id, [label]]) => h("a", { href: "#" + id, "aria-current": page() === id ? "page" : null }, label, count[id] ? h("b", {}, String(count[id])) : null)),
    ...(rest || ui.more ? [h("button", { onclick: () => { ui.more = !ui.more; chrome(); } }, ui.more ? "Less" : "More")] : []));
  statusBar();
}

function render() {
  if (!state) return;
  const view = starting() ? "start" : "dash";
  const draw = () => {
    document.body.dataset.view = view;
    $("tip").hidden = true;
    if (view === "start") document.title = "styr"; else chrome();
    // The title of a page is on the water, the rest is on land.
    const [title, ...rest] = view === "start" ? [null, ...start()] : PAGES[page()][1]();
    $("deck").replaceChildren(...[title].filter(Boolean));
    $("main").replaceChildren(...rest.filter(Boolean));
  };
  const changed = document.body.dataset.view && document.body.dataset.view !== view;
  if (changed && document.startViewTransition && !matchMedia("(prefers-reduced-motion: reduce)").matches) document.startViewTransition(draw); else draw();
}

async function refresh(force) {
  const s = await api("/api/state");
  const text = JSON.stringify(s);
  if (text === stateText && !force) return;
  state = s;
  stateText = text;
  if (!ui.asked) checkUsage().catch(() => {}); // there may not have been a project until now
  // Never rebuild a page while someone is typing in it.
  const a = document.activeElement;
  const typing = a && $("main").contains(a) && ["INPUT", "TEXTAREA", "SELECT"].includes(a.tagName) && a.type !== "checkbox";
  if (force || (!typing && !ui.editing)) render(); else if (!starting()) chrome();
}

addEventListener("hashchange", () => { ui.editing = false; $("drawer").hidden = true; if (page() !== "agents") ui.run = null; render(); });
refresh(true).catch((e) => $("main").replaceChildren(card("", "Cannot open the dashboard", h("p", {}, e.message))));
setInterval(() => document.visibilityState === "visible" && refresh(false).catch(() => {}), 4000);
// Asking is up to the server, which does not do it every time.
setInterval(() => document.visibilityState === "visible" && checkUsage().catch(() => {}), 60000);
