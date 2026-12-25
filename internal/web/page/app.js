// The web cockpit: a remote control for the sessions cicoria shares, made for
// a phone first.
//
// A session is a conversation: what you asked, what the agent says, the tools
// it uses folded into a line, and at the bottom, by the thumb, what it asks
// and the box to write to it. Its screen and its changes are a tab away.
// Nothing is done on the user's behalf. The page is drawn once and then
// changed only where something changed, so that focus, scroll and a screen
// reader's place stay where they were.
"use strict";

const $ = (sel, root = document) => root.querySelector(sel);
const main = $("#main");
const home = $("#home");

// The token comes in the link, after # so that it never reaches the server
// (?t= of older links still works). The browser keeps it for this address and
// port, as a cookie would not be, so that a closed tab can be opened again; it
// is worth nothing once the cockpit stops. It leaves the address bar.
const fromHash = new URLSearchParams(location.hash.slice(1)).get("t");
const token = (() => {
  const t = fromHash || new URLSearchParams(location.search).get("t");
  try {
    if (t) localStorage.setItem("token", t);
    return t || localStorage.getItem("token") || "";
  } catch {
    return t || "";
  }
})();
if (location.search || fromHash) history.replaceState(null, "", "/" + (fromHash ? "" : location.hash));

let snap = { workspace: "", sessions: [] };
let loaded = false;
let stream = null; // stops the event stream that is open
let watched = null;
let view = null;
const seen = new Map(); // id → the status last seen, to tell what changed
const threads = new Map(); // id → its conversation, the oldest entry first

// ---- Small tools.

function el(tag, attrs = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") e.className = v;
    else if (k === "text") e.textContent = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (v !== false && v != null) e.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat()) if (c != null && c !== false) e.append(c);
  return e;
}

// set changes a node's text only when it differs.
function set(node, text) {
  if (node.textContent !== text) node.textContent = text;
}

// sync makes a list's children match items by key, keeping the nodes that
// stay: create makes a new one, paint brings one up to date.
function sync(list, items, key, create, paint) {
  // Those that go leave first, so that the ones that stay are not moved: a
  // node that moves loses focus and selection.
  const keys = new Set(items.map((x) => String(key(x))));
  for (const n of [...list.children]) if (!keys.has(n.dataset.key)) n.remove();
  const old = new Map([...list.children].map((n) => [n.dataset.key, n]));
  let at = list.firstElementChild;
  for (const item of items) {
    const k = String(key(item));
    let node = old.get(k);
    if (!node) {
      node = create(item);
      node.dataset.key = k;
    }
    paint(node, item);
    if (node !== at) list.insertBefore(node, at);
    else at = at.nextElementSibling;
  }
}

// announce says something to a screen reader. Each thing said is a line
// of its own, so that one does not cut off another.
function announce(text) {
  const a = $("#announce");
  const p = el("p", { text });
  a.append(p);
  setTimeout(() => p.remove(), 15000);
  while (a.children.length > 6) a.firstElementChild.remove();
}

function api(path, init = {}) {
  return fetch(path, { ...init, headers: { ...init.headers, Authorization: `Bearer ${token}` } });
}

function short(text, n = 70) {
  const one = text.replace(/\s+/g, " ").trim();
  return one.length > n ? one.slice(0, n - 1) + "…" : one;
}

// span tells a length of time in its largest unit.
function span(iso) {
  const t = Date.parse(iso);
  if (!t || t < 0) return "";
  const s = Math.max(0, (Date.now() - t) / 1000);
  if (s < 60) return "a moment";
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 172800) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / 86400)}d`;
}

// ---- What a session is doing, in words.

function group(s) {
  switch (s.status) {
    case "needs input": return "needs";
    case "working": case "starting": return "working";
    case "exited": return "exited";
    default: return "idle";
  }
}

function mark(s) {
  if (s.status === "working" && s.stalled) return "stalled";
  return s.lane === "review" ? "review" : group(s);
}

const bySince = (a, b) => Date.parse(a.since) - Date.parse(b.since);

// inLane gives the sessions of a column of the board. Of those that need you,
// who has waited longest comes first.
function inLane(k) {
  const items = snap.sessions.filter((s) => s.lane === k);
  return k === "needs" ? items.sort(bySince) : items;
}

// review says what there is to look at in a session to review.
function review(s) {
  const n = (k, one, many) => `${k} ${k === 1 ? one : many}`;
  return [
    s.changed && n(s.changed, "file changed", "files changed"),
    s.commits && n(s.commits, "commit", "commits"),
    s.notes && n(s.notes, "note not sent", "notes not sent"),
  ].filter(Boolean).join(", ");
}

function state(s) {
  const t = span(s.since);
  switch (s.status) {
    case "needs input": return `Needs you, waiting ${t}`;
    case "working": return s.stalled ? `Working, but quiet for ${t}` : `Working for ${t}`;
    case "starting": return "Starting";
    case "exited": return `Exited ${t} ago`;
    default: return s.background ? `Idle · ${s.background} in background` : `Finished its turn ${t} ago`;
  }
}

// A tool whose use is a question to you: the agent's words above its choices
// say more than its name does.
const asking = (s) => !!s.tool && /^(askuserquestion|ask_user|exitplanmode)/i.test(s.tool.name);

// asks is the one line that says what a session waiting for you wants.
function asks(s) {
  if (asking(s) && s.prompt) return s.prompt;
  if (s.question) return s.question;
  if (s.prompt) return s.prompt;
  if (s.tool) return s.tool.detail ? `${s.tool.name}: ${short(s.tool.detail)}` : `Wants to use ${s.tool.name}`;
  return "Waiting for you: open it to see its screen.";
}

// doing says what an agent at work is busy with, when it tells.
function doing(s) {
  if (s.status !== "working" || !s.tool) return "";
  return s.tool.detail ? `Using ${s.tool.name}: ${s.tool.detail}` : `Using ${s.tool.name}`;
}

// The columns of the board, which the list follows too.
const GROUPS = [["needs", "Needs you"], ["working", "Working"], ["review", "To review"], ["settled", "Settled"]];

// kept reads and writes what this browser remembers, when it lets the page.
const kept = {
  get(k) { try { return localStorage.getItem(k) || ""; } catch { return ""; } },
  set(k, v) { try { v ? localStorage.setItem(k, v) : localStorage.removeItem(k); } catch { /* this page only */ } },
};

function clock(iso) {
  const t = new Date(iso);
  const time = t.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return t.toDateString() === new Date().toDateString() ? time : `${t.toLocaleDateString([], { day: "numeric", month: "short" })}, ${time}`;
}

const many = (n, one, more) => (n === 1 ? `${/^[aeiou]/.test(one) ? "an" : "a"} ${one}` : `${n} ${more}`);

// ---- The stream.

function setOnline(on) {
  document.body.classList.toggle("online", on);
  set($("#conn"), on ? "live" : "offline");
  $("#offline").hidden = on || !loaded;
}

// connect streams the snapshots, with the screen of the session watched.
// The stream is a fetch, so that the token goes in a header and not in
// the address; it is opened again when it drops, a little later each time.
function connect(watch, again = false) {
  if (stream && watched === watch && !again) return;
  stream?.abort();
  watched = watch;
  const ctl = (stream = new AbortController());
  listen(watch, ctl).catch(() => {});
}

let heard = 0; // when the stream last gave a sign of life

async function listen(watch, ctl) {
  for (let wait = 1000; !ctl.signal.aborted; wait = Math.min(wait * 2, 30000)) {
    try {
      const r = await api("/events" + (watch ? `?watch=${encodeURIComponent(watch)}` : ""), { signal: ctl.signal });
      // A stream that is refused is not tried again: the token is not taken.
      if (r.status === 401) return gone(ctl);
      if (r.ok) {
        setOnline(true);
        heard = Date.now();
        wait = 500;
        const reader = r.body.pipeThrough(new TextDecoderStream()).getReader();
        let buf = "";
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          heard = Date.now();
          buf += value;
          let end;
          while ((end = buf.indexOf("\n\n")) >= 0) {
            const lines = buf.slice(0, end).split("\n");
            buf = buf.slice(end + 2);
            const data = lines.filter((l) => l.startsWith("data: ")).map((l) => l.slice(6)).join("\n");
            if (data) (lines.includes("event: thread") ? told : received)(JSON.parse(data));
          }
        }
      }
    } catch {
      // The stream dropped, or was stopped for another one.
    }
    if (ctl.signal.aborted) return;
    setOnline(false);
    await new Promise((done) => setTimeout(done, wait));
  }
}

// A phone that slept comes back to a stream that is dead and does not say so:
// one silent for longer than two beats is opened again.
function revive() {
  if (stream && document.visibilityState === "visible" && Date.now() - heard > 35000) {
    heard = Date.now();
    connect(watched, true);
  }
}
document.addEventListener("visibilitychange", revive);
window.addEventListener("online", revive);
setInterval(revive, 5000);

function received(data) {
  snap = data;
  loaded = true;
  $("#offline").hidden = document.body.classList.contains("online");
  notice();
  update();
}

// told takes what is new in a conversation: entries come whole, a new one or
// one that changed, and those before the first one are kept no more.
function told({ id, first, entries }) {
  const all = new Map((threads.get(id) || []).filter((e) => e.n >= first).map((e) => [e.n, e]));
  for (const e of entries) all.set(e.n, e);
  threads.set(id, [...all.values()].sort((a, b) => a.n - b.n));
  view?.update();
}

function gone(ctl) {
  setOnline(false);
  if (stream === ctl) stream = null;
  // Another tab may have opened a newer link since.
  if (kept.get("token") === token) kept.set("token", "");
  view = null;
  document.body.dataset.route = "gone";
  $("#offline").hidden = true;
  home.replaceChildren();
  main.replaceChildren(el("div", { class: "notice" },
    el("h1", { text: "This link no longer works" }),
    el("p", { text: "cicoria makes a new link each time the web cockpit starts. Open the one it shows now." })));
}

// notice says which statuses changed, and what a session asks when it
// starts to need you.
function notice() {
  const said = [];
  for (const s of snap.sessions) {
    const was = seen.get(s.id);
    if (was && was !== s.status) {
      said.push(s.status === "needs input" ? `${s.name} needs you: ${asks(s)}`
        : `${s.name}: ${s.status !== "idle" ? s.status : s.background ? `idle, ${s.background} in background` : "finished its turn"}`);
    }
    seen.set(s.id, s.status);
  }
  for (const line of said) announce(line);
}

// title names the session open and counts the sessions that need you.
function title() {
  const needs = snap.sessions.filter((s) => group(s) === "needs").length;
  const open = snap.sessions.find((s) => s.id === route()?.id);
  document.title = (needs ? `(${needs}) ` : "") + (open ? `${open.name} – cicoria` : "cicoria");
}

// act asks something of a session. What came of it is said to the page's
// toast; what was done shows in the conversation too.
async function act(s, what, body, done) {
  let r;
  try {
    r = await api(`/api/sessions/${encodeURIComponent(s.id)}/${what}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  } catch {
    toast("Not done: cicoria cannot be reached.", true);
    return false;
  }
  if (!r.ok) {
    toast(`Not done: ${(await r.text()).trim() || `error ${r.status}`}.`, true);
    return false;
  }
  if (done) toast(done);
  return true;
}

// toast says what came of what the user did. What failed stays until it is
// dismissed.
function toast(text, failed = false) {
  announce(text);
  const box = $(".toast");
  if (!box) return;
  const t = el("p", { class: failed ? "failed" : "" }, el("span", { text }),
    failed ? el("button", { type: "button", class: "ghost", onclick: () => t.remove() }, "Close") : null);
  box.replaceChildren(t);
  if (!failed) setTimeout(() => t.remove(), 3000);
}

// ---- Routes: the list, the board, a session and its tabs.

function route() {
  if (location.hash === "#/board") return { board: true };
  const m = location.hash.match(/^#\/s\/([^/]+)(?:\/(chat|screen|changes))?$/);
  return m ? { id: decodeURIComponent(m[1]), tab: m[2] || null } : null;
}

const link = (id, tab) => `#/s/${encodeURIComponent(id)}${tab ? `/${tab}` : ""}`;

function render() {
  const r = route();
  document.body.dataset.route = !r ? "home" : r.board ? "board" : "session";
  // Another tab of the session open keeps the page as it is.
  if (r?.id && view?.id === r.id) {
    view.show(r.tab);
    return;
  }
  view = !r ? emptyView() : r.board ? boardView() : sessionView(r.id);
  main.replaceChildren(view.root);
  view.show?.(r.tab);
  // The conversation and the screen of the session open come with the
  // snapshots.
  connect(r?.id || null);
  update();
  // A screen reader lands on the name of what was opened.
  if (r) (view.focus || main).focus({ preventScroll: true });
}

function update() {
  if (!loaded) return;
  // A wide screen has the list beside the session: rather than an empty
  // pane, it opens the session that matters most.
  const r = route();
  if (!r && wide.matches) {
    const s = first();
    if (s) {
      location.replace(link(s.id));
      return;
    }
  }
  // A phone has the list, which is the board one column under the other.
  if (r?.board && !wide.matches) {
    location.replace("#");
    return;
  }
  boardToggle.setAttribute("aria-pressed", String(!!r?.board));
  title();
  list.update();
  view?.update();
}

const wide = window.matchMedia("(min-width: 900px)");

// Board opens the board; pressed again, it goes back to where it was.
const boardToggle = $("#board-toggle");
let beforeBoard = "#";
boardToggle.onclick = () => {
  if (route()?.board) location.hash = beforeBoard;
  else {
    beforeBoard = location.hash || "#";
    location.hash = "#/board";
  }
};
wide.addEventListener("change", update);

// first is the session to look at first: the one that has waited for you
// longest, or else the one whose state changed last.
function first() {
  return inLane("needs")[0] || [...snap.sessions].sort(bySince).at(-1);
}

// ---- The list, by what each session needs of you.

const list = (() => {
  const empty = el("p", { class: "empty" },
    "No session is shared. In cicoria, open the web cockpit with ctrl+a v and press space on a session.");
  const groups = GROUPS.map(([k, label]) => {
    const ul = el("ul", { class: "sessions" });
    const count = el("span", { class: "count" });
    const section = el("section", { class: `group g-${k}` }, el("h2", {}, label, " ", count), ul);
    return { k, ul, count, section };
  });
  home.append(empty, ...groups.map((g) => g.section));

  return {
    update() {
      set($("#workspace"), snap.workspace);
      empty.hidden = snap.sessions.length > 0;
      const open = route()?.id;
      for (const g of groups) {
        const items = inLane(g.k);
        g.section.hidden = !items.length;
        set(g.count, String(items.length));
        sync(g.ul, items, (s) => s.id, row, (li, s) => li.paint(s, open));
      }
    },
  };
})();

function row() {
  const badge = el("span", { class: "badge", "aria-hidden": "true" });
  const name = el("h3", { class: "name" });
  const time = el("span", { class: "time", "aria-hidden": "true" });
  const line = el("p", { class: "sr-only" });
  const what = el("p", { class: "what" });
  const where = el("p", { class: "where" });
  const open = el("a", {}, badge, el("span", { class: "grow" }, el("span", { class: "top" }, name, time), line, what, where));
  const li = el("li", {}, open);
  li.paint = (s, current) => {
    const l = s.lane;
    open.href = link(s.id);
    open.className = l;
    if (s.id === current) open.setAttribute("aria-current", "page");
    else open.removeAttribute("aria-current");
    badge.className = `badge ${mark(s)}`;
    li.classList.toggle("unseen", s.unseen);
    set(name, s.name);
    set(time, span(s.since).replace("a moment", "now"));
    set(line, state(s) + (s.unseen ? ", while you were away" : ""));
    const text = l === "needs" ? asks(s) : doing(s) || (s.status === "working" ? "" : gist(s.answer));
    what.hidden = !text;
    set(what, short(text, 140));
    const bits = [s.agent, s.worktree ? `worktree ${s.worktree}` : s.path !== snap.workspace && s.project,
      s.branch !== s.worktree && s.branch && `on ${s.branch}`,
      review(s), s.stalled && "quiet", s.background && `${s.background} in background`,
      s.queue.length && `${s.queue.length} queued${s.paused ? ", held back" : ""}`, !s.control && "watch only"];
    set(where, bits.filter(Boolean).join(", "));
  };
  return li;
}

// gist is the first line of an answer, without the marks of its Markdown.
function gist(text) {
  const l = (text || "").split("\n").find((x) => /\w/.test(x) && !x.startsWith("```")) || "";
  return l.replace(/^[\s#>*-]+/, "").replace(/\*\*|`/g, "");
}

// ---- The board, on a wide screen: the columns side by side, a card for each
// session.

function boardView() {
  const cols = GROUPS.map(([k, label]) => {
    const ul = el("ul", { class: "sessions" });
    const count = el("span", { class: "count" });
    const none = el("p", { class: "none", text: "None" });
    const section = el("section", { class: "column", "aria-labelledby": `col-${k}` },
      el("h2", { id: `col-${k}` }, label, " ", count), none, ul);
    return { k, ul, count, none, section };
  });
  const name = el("h1", { class: "sr-only", tabindex: "-1", text: "Board" });
  return {
    root: el("div", { class: "board" }, name, el("div", { class: "board-track" }, cols.map((c) => c.section))),
    focus: name,
    update() {
      for (const c of cols) {
        const items = inLane(c.k);
        set(c.count, String(items.length));
        c.none.hidden = items.length > 0;
        sync(c.ul, items, (s) => s.id, row, (li, s) => li.paint(s, null));
      }
    },
  };
}

function emptyView() {
  const p = el("p", { class: "empty" });
  return {
    root: el("div", { class: "pick" }, p),
    update() {
      set(p, snap.sessions.length ? "Open a session to see what it is doing and answer it." : "");
    },
  };
}

// ---- What the agent did, in words.

// KINDS tells the tools of the agents apart by name, the first that fits: the
// verb, and what is counted. Those with a "one" count each file once.
const KINDS = [
  { is: /^(askuserquestion|ask_user)/i, all: () => "asked you" },
  { is: /^exitplanmode/i, all: () => "showed its plan" },
  { is: /todo|^task(create|update|list|get)|update_plan/i, verb: "Updated its list", all: () => "updated its list" },
  { is: /^(agent|task)$/i, verb: "Started", all: (n) => `started ${many(n, "subagent", "subagents")}` },
  { is: /web|fetch|url|browser/i, verb: "Looked up", all: (n) => `looked up ${many(n, "page", "pages")}` },
  { is: /bash|shell|exec|command|terminal/i, verb: "Ran", all: (n) => `ran ${many(n, "command", "commands")}` },
  { is: /edit|write|replace|patch|create|delete|move/i, verb: "Edited", one: true, all: (n) => `edited ${many(n, "file", "files")}` },
  { is: /read|view|cat$/i, verb: "Read", one: true, all: (n) => `read ${many(n, "file", "files")}` },
  { is: /grep|glob|search|find|list|^ls$/i, verb: "Searched", all: (n) => (n === 1 ? "searched" : `searched ${n} times`) },
  { is: /./, all: (n) => `used ${many(n, "other tool", "other tools")}` },
];
const kindOf = (tool) => KINDS.find((k) => k.is.test(tool.name)) || KINDS.at(-1);

// steps says in one line what a run of tools did.
function steps(tools) {
  const by = new Map();
  for (const t of tools) {
    const k = kindOf(t);
    if (!by.has(k)) by.set(k, []);
    by.get(k).push(t.detail || "");
  }
  const text = [...by].map(([k, d]) => k.all(k.one ? new Set(d).size : d.length)).join(", ");
  return text[0].toUpperCase() + text.slice(1);
}

// inProject writes a path as the project sees it.
function inProject(s, detail) {
  const at = detail.startsWith("/") && !/\s/.test(detail) ? detail.lastIndexOf(`/${s.project}/`) : -1;
  return at < 0 ? detail : detail.slice(at + s.project.length + 2);
}

// ---- The agent's screen: its text, with its colours.

const BASE = ["black", "red", "green", "yellow", "blue", "magenta", "cyan", "white"];

// ansi256 gives a colour of the 256 a terminal has.
function ansi256(n) {
  if (n < 16) return `var(--a-${BASE[n % 8]})`;
  if (n > 231) return `rgb(${Array(3).fill(8 + (n - 232) * 10)})`;
  const c = (v) => (v ? 55 + v * 40 : 0);
  n -= 16;
  return `rgb(${c(Math.floor(n / 36))},${c(Math.floor(n / 6) % 6)},${c(n % 6)})`;
}

// sgr brings a style up to date with the numbers of an escape sequence.
function sgr(st, codes) {
  const p = codes.split(/[;:]/).map(Number);
  for (let i = 0; i < p.length; i++) {
    const n = p[i];
    if (n === 0) st = {};
    else if (n === 1) st = { ...st, bold: true };
    else if (n === 2) st = { ...st, dim: true };
    else if (n === 3) st = { ...st, italic: true };
    else if (n === 4) st = { ...st, under: true };
    else if (n === 7) st = { ...st, turned: true };
    else if (n === 22) st = { ...st, bold: false, dim: false };
    else if (n === 23) st = { ...st, italic: false };
    else if (n === 24) st = { ...st, under: false };
    else if (n === 27) st = { ...st, turned: false };
    else if (n === 38 || n === 48) {
      const k = n === 38 ? "fg" : "bg";
      if (p[i + 1] === 5) { st = { ...st, [k]: ansi256(p[i + 2]) }; i += 2; }
      else if (p[i + 1] === 2) { st = { ...st, [k]: `rgb(${p.slice(i + 2, i + 5)})` }; i += 4; }
    } else if (n === 39) st = { ...st, fg: null };
    else if (n === 49) st = { ...st, bg: null };
    else if (n >= 30 && n < 38 || n >= 90 && n < 98) st = { ...st, fg: ansi256(n % 10) };
    else if (n >= 40 && n < 48 || n >= 100 && n < 108) st = { ...st, bg: ansi256(n % 10) };
  }
  return st;
}

// drawScreen sets a screen as lines of styled text.
function drawScreen(text) {
  const out = [];
  let st = {};
  for (const line of text.split("\n")) {
    const spans = [];
    for (const [i, part] of line.split(/\x1b\[([\d;:]*)m/).entries()) {
      if (i % 2) { st = sgr(st, part); continue; }
      const t = part.replace(/\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b\[[\d;?]*[A-Za-z]/g, "");
      if (t) spans.push({ t, st });
    }
    while (spans.length && !spans.at(-1).st.bg) {
      const last = spans.at(-1);
      last.t = last.t.trimEnd();
      if (last.t) break;
      spans.pop();
    }
    if (!spans.length && !out.length) continue;
    for (const { t, st } of spans) {
      const e = document.createElement("span");
      e.textContent = t;
      const [fg, bg] = st.turned ? [st.bg || "var(--night)", st.fg || "var(--term)"] : [st.fg, st.bg];
      if (fg) e.style.color = fg;
      if (bg) e.style.background = bg;
      if (st.bold) e.style.fontWeight = "700";
      if (st.dim) e.style.opacity = ".65";
      if (st.italic) e.style.fontStyle = "italic";
      if (st.under) e.style.textDecoration = "underline";
      out.push(e);
    }
    out.push("\n");
  }
  while (out.at(-1) === "\n") out.pop();
  return out;
}

// LARGE and SMALL are the sizes, in pixels, the letters of a screen can have.
// shortcut: a screen wider than about 100 columns scrolls sideways on a phone,
// until cicoria can give the agent a narrower pane.
const LARGE = 13;
const SMALL = 6;

// screenPanel shows the screen as the agent lays it out, in letters small
// enough for its longest line to fit.
function screenPanel() {
  const page = el("code");
  const screen = el("pre", { class: "screen", tabindex: "0", "aria-label": "Its screen" }, page);
  const fresh = el("button", { type: "button", class: "ghost", hidden: true }, "Show what is new");
  const root = el("section", { class: "panel p-screen", "aria-label": "Screen" }, fresh, screen);
  let text = null;
  let drawn;
  // The screen is not changed under a reader who is in it: what is new waits
  // for them to ask.
  fresh.onclick = () => { paint(true); screen.focus(); };
  screen.onblur = () => paint();
  const atEnd = () => screen.scrollHeight - screen.scrollTop - screen.clientHeight < 40;
  function size() {
    if (!screen.clientWidth) return;
    const end = atEnd();
    const pad = getComputedStyle(screen);
    const room = screen.clientWidth - parseFloat(pad.paddingLeft) - parseFloat(pad.paddingRight);
    page.style.fontSize = `${LARGE}px`;
    const fits = Math.floor(LARGE * room / page.offsetWidth * 10) / 10;
    page.style.fontSize = `${Math.min(LARGE, Math.max(SMALL, fits))}px`;
    if (end) screen.scrollTop = screen.scrollHeight;
  }
  new ResizeObserver(size).observe(screen);
  document.fonts?.ready.then(size);
  function paint(force = false) {
    if (text === drawn) return;
    if (!force && drawn !== undefined && document.activeElement === screen) {
      fresh.hidden = false;
      return;
    }
    const end = drawn === undefined || atEnd();
    drawn = text;
    fresh.hidden = true;
    const lines = text == null ? [] : drawScreen(text);
    page.replaceChildren(...(lines.length ? lines : [text == null ? "Waiting for its screen…" : "Its screen is empty."]));
    size();
    if (end) screen.scrollTop = screen.scrollHeight;
  }
  return {
    root,
    update(s) {
      root.classList.toggle("light", snap.light);
      text = s.screen ?? (s.running ? null : "");
      paint();
    },
  };
}

// ---- The conversation.

// dress finishes the HTML of an answer: links open apart, tables and code
// scroll on their own, and code can be copied.
function dress(root) {
  for (const a of root.querySelectorAll("a")) {
    a.target = "_blank";
    a.rel = "noopener noreferrer";
  }
  for (const t of root.querySelectorAll("table")) {
    const box = el("div", { class: "wide", tabindex: "0", role: "region", "aria-label": "Table" });
    t.replaceWith(box);
    box.append(t);
  }
  for (const pre of root.querySelectorAll("pre")) {
    const box = el("div", { class: "code" });
    const b = el("button", { type: "button", class: "copy" }, "Copy");
    b.onclick = async () => {
      set(b, await copy(pre.textContent) ? "Copied" : "Select it to copy");
      setTimeout(() => set(b, "Copy"), 2000);
    };
    pre.tabIndex = 0;
    pre.replaceWith(box);
    box.append(pre, b);
  }
}

// copy works over plain HTTP too, where the page has no clipboard.
async function copy(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    const t = el("textarea", { class: "sr-only", readonly: true });
    t.value = text;
    document.body.append(t);
    t.select();
    const ok = document.execCommand("copy");
    t.remove();
    return ok;
  }
}

function threadPanel(id) {
  const list = el("ol", { class: "thread" });
  const none = el("p", { class: "empty" });
  const scroller = el("div", { class: "scroller", tabindex: "0", role: "region", "aria-label": "Conversation" }, none, list);
  const down = el("button", { type: "button", class: "down", hidden: true }, "See what is new");
  const root = el("section", { class: "panel p-chat", "aria-label": "Conversation" }, scroller, down);
  let follow = true; // the end is in sight, and is kept there
  let landed = false;
  let last = "";
  const end = () => { scroller.scrollTop = scroller.scrollHeight; down.hidden = true; };
  scroller.onscroll = () => {
    if (!scroller.clientHeight) return;
    follow = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 60;
    if (follow) down.hidden = true;
  };
  down.onclick = () => { follow = true; end(); scroller.focus({ preventScroll: true }); };
  new ResizeObserver(() => { if (follow && landed) end(); }).observe(scroller);

  // land opens a conversation at its end, or where a long last answer starts.
  function land() {
    if (!scroller.clientHeight || !list.children.length) return;
    landed = true;
    end();
    const n = list.lastElementChild;
    if (n.classList.contains("agent") && n.offsetHeight > scroller.clientHeight) scroller.scrollTop = n.offsetTop - 12;
  }

  function items(s) {
    const out = [];
    const all = threads.get(id) || [];
    // The tool at work, or that waits for your answer, is not done yet.
    const e = all.at(-1);
    const open = e?.kind === "tool" && s.tool && e.tool.name === s.tool.name && e.tool.detail === s.tool.detail;
    for (const e of open ? all.slice(0, -1) : all) {
      const run = out.at(-1);
      if (e.kind !== "tool") out.push({ key: `e${e.n}`, kind: e.kind, e });
      else if (run?.kind === "steps") run.tools.push(e.tool);
      else out.push({ key: `t${e.n}`, kind: "steps", tools: [e.tool] });
    }
    if (s.status === "working") out.push({ key: "live", kind: "live" });
    s.queue.forEach((m, i) => out.push({ key: `q${i}\u0000${m}`, kind: "queued", m, i }));
    return out;
  }

  const draw = {
    user() {
      const text = el("p", { class: "text" });
      const at = el("time");
      const li = el("li", { class: "user" }, el("span", { class: "sr-only", text: "You: " }), text, at);
      li.paint = ({ e }) => { set(text, (e.text || "").trim()); set(at, clock(e.at)); };
      return li;
    },
    agent() {
      const li = el("li", { class: "agent prose" });
      let html = null;
      li.paint = ({ e }) => {
        if (e.html === html) return;
        html = e.html;
        li.innerHTML = html;
        dress(li);
      };
      return li;
    },
    answer() {
      const text = el("p");
      const li = el("li", { class: "answer" }, text);
      li.paint = ({ e }) => set(text, `You answered: ${e.text}`);
      return li;
    },
    note() {
      const text = el("p");
      const li = el("li", { class: "said-of" }, text);
      li.paint = ({ e }) => set(text, e.text);
      return li;
    },
    steps() {
      const does = el("span");
      const only = el("code");
      const sum = el("summary", {}, does, only);
      const rows = el("ol");
      const li = el("li", { class: "steps" }, el("details", {}, sum, rows));
      li.paint = ({ tools }, s) => {
        // One tool on its own says what it did.
        const [t] = tools;
        const alone = tools.length === 1 && t.detail;
        set(does, alone ? kindOf(t).verb || t.name : steps(tools));
        only.hidden = !alone;
        set(only, alone ? inProject(s, t.detail) : "");
        sync(rows, tools.map((t, i) => ({ t, i })), ({ i }) => i,
          () => el("li", {}, el("span", { class: "verb" }), el("code")),
          (row, { t }) => {
            set(row.firstChild, kindOf(t).verb || t.name);
            set(row.lastChild, inProject(s, t.detail || ""));
            row.lastChild.hidden = !t.detail;
          });
      };
      return li;
    },
    live() {
      const text = el("p", { class: "text" });
      const detail = el("code");
      const li = el("li", { class: "live" }, el("span", { class: "badge", "aria-hidden": "true" }), el("div", {}, text, detail));
      li.paint = (_, s) => {
        li.firstChild.className = `badge ${mark(s)}`;
        set(text, s.stalled ? "Quiet for a while: look at its screen" : s.tool ? `Using ${s.tool.name}` : "Working");
        detail.hidden = !s.tool?.detail;
        set(detail, inProject(s, s.tool?.detail || ""));
      };
      return li;
    },
    queued() {
      const text = el("p", { class: "text" });
      const why = el("span");
      const back = el("button", { type: "button", class: "ghost" }, "Take back");
      const li = el("li", { class: "user queued" }, text, el("p", { class: "under" }, why, back));
      li.paint = ({ m, i }, s) => {
        set(text, m);
        set(why, s.paused ? "Held back in cicoria" : i ? `Queued, number ${i + 1}` : "Queued, goes next");
        back.setAttribute("aria-label", `Take back: ${short(m, 60)}`);
        back.onclick = () => act(s, "unqueue", { index: i, text: m }, "Taken back.");
      };
      return li;
    },
  };

  return {
    root,
    end() { follow = true; end(); },
    // shown is told when the tab comes back in sight.
    shown() { if (!landed) land(); else if (follow) end(); },
    update(s) {
      const all = items(s);
      const now = `${s.rev}`;
      const news = last && now !== last;
      last = now;
      none.hidden = all.length > 0;
      set(none, s.reports
        ? "Nothing said yet since cicoria started. What you ask and what it answers shows here."
        : "This agent does not tell cicoria what it says: look at its screen. What you send it from cicoria shows here.");
      sync(list, all, (x) => x.key, (x) => draw[x.kind](), (li, x) => li.paint(x, s));
      if (!landed) { land(); return; }
      if (follow) { end(); return; }
      if (news) down.hidden = false;
    },
  };
}

// ---- One session.

// wantsWords tells the choice after which the agent waits for you to say
// what to do instead.
const wantsWords = (label) => /\btell\b/i.test(label) || isField(label);
// isField tells the choice that is itself a field to write the answer in.
const isField = (label) => /^(\[.\] )?type (something|your|here)\b/i.test(label);

// SETTLE is how long a question is on the page before a tap answers it, so
// that one that opens under a finger answers nothing. A guess.
const SETTLE = 700;

// askCard is what the agent asks, and its choices, each a button.
function askCard(id, current, box) {
  const what = el("p", { class: "ask-text" });
  const tool = el("p", { class: "tool-name" });
  const detail = el("pre", { class: "tool-detail", tabindex: "0", "aria-label": "What it wants to do" });
  const prompt = el("p", { class: "prompt" });
  const options = el("div", { class: "options", role: "group", "aria-label": "Answers" });
  const note = el("p", { class: "note" });
  const later = el("button", { type: "button", class: "ghost to-box", onclick: () => box.focus() }, "Write a message for later");
  const words = el("textarea", { id: `why-${id}`, rows: 2 });
  const give = el("button", { type: "submit", class: "primary" }, "Answer");
  const back = el("button", { type: "button", class: "ghost" }, "Other answers");
  const instead = el("form", { class: "instead", hidden: true },
    el("label", { for: `why-${id}`, text: "What do you want to tell it?" }), words, el("div", { class: "row" }, back, give));
  const fold = el("button", { type: "button", class: "fold", "aria-controls": `ask-${id}` });
  const body = el("div", { class: "ask-body", id: `ask-${id}` }, what, tool, detail, prompt, options, instead, note, later);
  const root = el("section", { class: "ask", "aria-label": "It asks", hidden: true }, fold, body);
  let key = "";
  let picked = null;
  let timer = 0;

  let held = -1; // the choice that had focus when it was locked or drawn again
  const hold = () => {
    const i = [...options.children].indexOf(document.activeElement);
    if (i >= 0) held = i;
  };
  const lock = (on) => {
    if (on) hold();
    for (const b of [...options.children, give]) b.disabled = on;
    if (on) return;
    // Focus goes back to its place, unless the user took it elsewhere.
    if (held >= 0 && document.activeElement === document.body) options.children[held]?.focus();
    held = -1;
  };
  let unfolded = true;
  const open = (on) => {
    unfolded = on;
    body.hidden = !on;
    fold.setAttribute("aria-expanded", String(on));
    const s = current();
    set(fold, on || !s ? "It asks" : `It asks: ${short(asks(s), 80)}`);
  };
  fold.onclick = () => open(!unfolded);
  const choose = async (index, label, message) => {
    const s = current();
    if (!s) return;
    lock(true);
    const field = isField(label);
    const ok = await act(s, "choose", { index, text: label, words: field ? message : "" }, // The conversation, or the box itself, shows it.
      s.reports ? "" : `Answered: ${short(field ? message : label, 60)}`);
    if (ok && message && !field) tell(message);
    // Taken, the question leaves the page; if it does not, it can be
    // answered again.
    clearTimeout(timer);
    timer = setTimeout(() => lock(false), ok ? 4000 : 0);
    return ok;
  };
  // tell sends what to do instead once the menu has left the screen; if it
  // does not go, it is put back in the message box, after what is there.
  async function tell(msg) {
    for (let i = 0; i < 20 && current()?.choices?.length; i++) await new Promise((r) => setTimeout(r, 250));
    const s = current();
    if (!s || !(await act(s, "send", { text: msg }, "Sent."))) box.write(msg);
  }
  const pick = (p) => {
    picked = p;
    instead.hidden = !p;
    options.hidden = later.hidden = !!p;
    words.required = !!p && isField(p.label);
    if (p) words.focus();
  };
  back.onclick = () => { pick(null); options.firstElementChild?.focus(); };
  instead.onsubmit = async (e) => {
    e.preventDefault();
    const p = picked, text = words.value;
    const ok = await choose(p.index, p.label, text.trim());
    // What was written or picked meanwhile stays.
    if (ok && words.value === text && (!picked || picked === p)) words.value = "";
  };

  return {
    root,
    open,
    update(s) {
      const needs = group(s) === "needs";
      root.hidden = !needs;
      if (!needs) { key = ""; held = -1; return; }
      const menu = s.control && s.running && s.choices?.length ? s.choices : [];
      const now = JSON.stringify([s.since, s.question, s.prompt, s.tool, menu]);
      if (now === key) return;
      key = now;
      open(unfolded);
      const named = s.tool && !asking(s);
      set(what, named || !s.tool ? s.question || s.prompt || "It is waiting for you." : asks(s));
      set(tool, named ? `${s.tool.name}, in ${s.path || s.project}` : "");
      tool.hidden = !named;
      set(detail, s.tool?.detail || "");
      detail.hidden = !s.tool?.detail;
      // The line above the choices is shown when it says more than the
      // question and the command do.
      set(prompt, s.prompt || "");
      prompt.hidden = asking(s) || !s.question || !s.prompt || s.prompt === s.question || s.prompt.replace(/^\$ /, "") === s.tool?.detail;
      pick(null);
      hold();
      options.replaceChildren(...menu.map((c, i) => {
        // Of several answers, each is ticked, and the last button sends them.
        const box = c.match(/^\[(.)\] (.*)$/);
        return el("button", {
          type: "button", class: box ? "tick" : menu[0][0] === "[" ? "submit" : "", "aria-pressed": box ? String(box[1] === "x") : null,
          onclick: () => wantsWords(c) ? pick({ index: i, label: c }) : choose(i, c),
        }, box ? box[2] : c);
      }));
      options.hidden = !menu.length;
      set(note, menu.length ? "" : !s.control ? "Shared to watch: answer it in the terminal, or queue a message."
        : "Answer it in your own words below, or look at its screen.");
      note.hidden = !!menu.length;
      later.hidden = !menu.length;
      lock(true);
      clearTimeout(timer);
      timer = setTimeout(() => lock(false), SETTLE);
    },
  };
}

// composer is the box to write to the agent. Empty, its button stops a turn;
// written in, it sends, or queues what cannot go at once.
function composer(id, current, sent) {
  const text = el("textarea", { id: `msg-${id}`, rows: 1, autocomplete: "off" });
  const label = el("label", { for: `msg-${id}`, class: "sr-only" });
  const later = el("button", { type: "button", class: "later" }, "Queue");
  const send = el("button", { type: "submit", class: "send", "aria-label": "Send now" });
  const stop = el("button", { type: "button", class: "stop", "aria-label": "Stop its turn" });
  const form = el("form", { class: "composer" }, label, text, later, send, stop);
  // Stopping is asked twice: the agent leaves what it was doing.
  const stopYes = el("button", { type: "button", class: "danger" }, "Stop it");
  const stopNo = el("button", { type: "button", class: "ghost" }, "Keep going");
  const sure = el("div", { class: "sure", role: "group", "aria-label": "Stop its turn", hidden: true },
    el("p", { text: "Stop its turn? It waits for you then." }), stopNo, stopYes);
  const why = el("p", { class: "why" });
  const root = el("div", {}, why, sure, form);
  const touch = window.matchMedia("(pointer: coarse)");
  let busy = false;

  text.value = kept.get(`draft:${id}`);
  // grow gives the box the height of what is in it, for the browsers that do
  // not do it from the style.
  const grow = () => {
    if (CSS.supports("field-sizing", "content")) return;
    text.style.height = "auto";
    text.style.height = `${text.scrollHeight + 2}px`;
  };
  const write = (value) => { text.value = value; text.oninput(); };
  text.oninput = () => { kept.set(`draft:${id}`, text.value); grow(); paint(); };

  async function go(how) {
    const s = current();
    const msg = text.value.trim();
    if (!msg || !s || busy) return;
    busy = true;
    paint();
    const ok = await act(s, how, { text: msg }, how === "send" ? "Sent." : "Queued.");
    busy = false;
    // What was written meanwhile stays.
    if (ok && text.value.trim() === msg) write("");
    paint();
    if (ok) sent();
  }
  later.onclick = () => go("queue");
  form.onsubmit = (e) => { e.preventDefault(); go("send"); };
  // With a keyboard enter sends, as in a chat; on a phone it is a new line.
  text.onkeydown = (e) => {
    if (e.key !== "Enter" || e.isComposing || e.shiftKey || touch.matches && !e.ctrlKey && !e.metaKey) return;
    e.preventDefault();
    go(current()?.now ? "send" : "queue");
  };
  const ask = (on) => { sure.hidden = !on; form.hidden = on; };
  stop.onclick = () => { ask(true); stopNo.focus(); };
  stopNo.onclick = () => { ask(false); text.focus(); };
  stopYes.onclick = async () => {
    ask(false);
    const s = current();
    if (s) await act(s, "interrupt", {}, "Stopped.");
  };

  function paint() {
    const s = current();
    if (!s) return;
    const g = group(s);
    const written = !!text.value.trim();
    const canStop = s.control && s.running && (g === "working" || g === "needs");
    if (!canStop && !sure.hidden) ask(false);
    stop.hidden = !canStop || written;
    send.hidden = !s.now || !stop.hidden;
    // An idle agent gets a queued message at once: one button does.
    later.hidden = !written && s.now || !stop.hidden || s.now && g === "idle";
    later.classList.toggle("primary", !s.now);
    send.disabled = later.disabled = !written || busy;
    set(why, !s.control ? "Shared to watch: you can queue messages for it."
      : !s.running ? "It is not running: a message waits in the queue."
      : written && !s.now ? "It goes in the queue, and is sent when the agent is ready."
      : "");
    why.hidden = !why.textContent;
  }
  return {
    root,
    write(value) { write(text.value.trim() ? `${text.value.trimEnd()}\n${value}` : value); },
    focus() { form.classList.remove("aside"); text.focus(); },
    update(s) {
      set(label, `Message to ${s.name}`);
      text.placeholder = group(s) === "needs" && s.now ? `Answer ${s.name}` : `Message ${s.name}`;
      // A menu is answered with its choices: the box makes room for them,
      // unless something is written in it.
      form.classList.toggle("aside", group(s) === "needs" && !!s.choices?.length && s.control
        && !text.value.trim() && document.activeElement !== text);
      grow();
      paint();
    },
  };
}

function sessionView(id) {
  const current = () => snap.sessions.find((x) => x.id === id) || null;
  let tab = null;

  const name = el("h1", { class: "name", tabindex: "-1" });
  const badge = el("span", { class: "badge", "aria-hidden": "true" });
  const stateText = el("span");
  const where = el("p", { class: "where" });
  const head = el("header", { class: "head" },
    el("a", { class: "back", href: "#", "aria-label": "All sessions" }),
    el("div", { class: "grow" }, name, el("p", { class: "state" }, badge, stateText)), where);

  const count = el("span", { class: "count" });
  const tabs = [["chat", "Conversation"], ["screen", "Screen"], ["changes", "Changes"]].map(([k, text]) => {
    const a = el("a", { href: link(id, k), class: `tab t-${k}` }, text, k === "changes" ? [" ", count] : null);
    // Tabs take no step back: from any of them it goes to the list.
    a.onclick = (e) => { e.preventDefault(); location.replace(a.href); };
    return { k, a };
  });

  const chat = threadPanel(id);
  const screen = screenPanel();
  const changes = changesPanel(id);
  const box = composer(id, current, () => chat.end());
  const ask = askCard(id, current, box);
  const foot = el("footer", { class: "foot" }, el("div", { class: "toast" }), ask.root, box.root);

  const gone = el("div", { class: "notice", hidden: true },
    el("h1", { text: "This session is not shared any more" }),
    el("p", {}, "It may have been closed, or its sharing turned off in cicoria. ", el("a", { href: "#", text: "See the shared sessions" })));
  const body = el("div", { class: "session" }, head, el("nav", { class: "tabs", "aria-label": "Views" }, tabs.map((t) => t.a)),
    el("div", { class: "panels" }, chat.root, screen.root, changes.root), foot);

  // place shows a tab: without one named, what tells most of the agent.
  function place(s) {
    const t = tab || (s.reports ? "chat" : "screen");
    if (body.dataset.tab === t) return;
    body.dataset.tab = t;
    for (const x of tabs) {
      if (x.k === t) x.a.setAttribute("aria-current", "page");
      else x.a.removeAttribute("aria-current");
    }
    // The question makes room for what was opened to look at.
    ask.open(chat.root.getClientRects().length > 0);
    if (t === "chat") chat.shown();
  }

  return {
    id,
    root: el("div", { class: "holder" }, body, gone),
    focus: name,
    show(t) { tab = t; this.update(); },
    update() {
      const s = current();
      body.hidden = !s;
      gone.hidden = !!s || !loaded;
      if (!s) return;
      place(s);
      set(name, s.name);
      badge.className = `badge ${mark(s)}`;
      set(stateText, state(s));
      set(where, [`${s.agent} in ${s.path || s.project}`, s.worktree && `worktree ${s.worktree}`,
        s.branch !== s.worktree && s.branch && `on ${s.branch}`, !s.control && "watch only"].filter(Boolean).join(", "));
      set(count, s.changed || s.touched ? String(s.changed || s.touched) : "");
      ask.update(s);
      box.update(s);
      chat.update(s);
      screen.update(s);
      changes.update(s, changes.root.getClientRects().length > 0);
    },
  };
}

// ---- Its changes: the files, then the diff of one. They follow the agent:
// they are read again when it touches a file or its state moves on, and
// at most every few seconds.

function changesPanel(id) {
  let s = null;
  let files = null;
  let filesKey = "";
  let diff = null; // { path, text }
  let last = "";
  let at = 0;
  let loading = false;
  const scope = el("p", { class: "hint" });
  const count = el("span", { class: "count" });
  const title = el("h2", { id: `ch-${id}` }, "Its changes ", count);
  const body = el("div", { class: "changes-body" });
  const root = el("section", { class: "panel p-changes", "aria-labelledby": `ch-${id}` },
    el("div", { class: "ch-head" }, title, scope), body);

  async function load() {
    if (loading) return;
    loading = true;
    at = Date.now();
    let list = [];
    try {
      const r = await api(`/api/sessions/${encodeURIComponent(id)}/changes`);
      list = r.ok ? await r.json() : [];
    } catch { /* kept as it was */ list = files || []; }
    let d = diff;
    if (diff) {
      try {
        const r = await api(`/api/sessions/${encodeURIComponent(id)}/diff?path=${encodeURIComponent(diff.path)}`);
        d = { path: diff.path, text: r.ok ? await r.text() : null };
      } catch { /* kept as it was */ }
    }
    loading = false;
    const k = JSON.stringify([list, d]);
    if (k === filesKey && files !== null) return;
    filesKey = k;
    files = list;
    diff = d;
    paint();
  }
  async function open(path) {
    diff = { path, text: "" };
    filesKey = "";
    at = 0;
    await load();
    body.querySelector(".to-files")?.focus();
  }
  // next opens the file after this one, to read the changes in a row.
  function next(path) {
    const f = files[files.findIndex((x) => x.path === path) + 1];
    return f && el("button", { type: "button", class: "ghost", onclick: () => { root.scrollTop = 0; open(f.path); } }, "Next file");
  }
  function paint() {
    // Focus stays on the file it was on.
    const had = body.contains(document.activeElement) ? document.activeElement.dataset.path : undefined;
    set(count, files?.length ? `${files.length} file${files.length === 1 ? "" : "s"}` : "");
    if (files === null) {
      body.replaceChildren(el("p", { class: "empty", text: "Loading its changes…" }));
    } else if (diff) {
      body.replaceChildren(
        el("div", { class: "diff-head" },
          el("button", { type: "button", class: "ghost to-files", onclick: () => {
            const was = diff.path;
            diff = null;
            filesKey = "";
            paint();
            body.querySelector(`[data-path="${CSS.escape(was)}"]`)?.focus();
          } }, "‹ All files"),
          el("h3", { class: "path", text: diff.path }), next(diff.path)),
        diff.text === null ? el("p", { class: "empty", text: "This file has no changes any more." }) : diffView(diff.text));
    } else if (!files.length) {
      body.replaceChildren(el("p", { class: "empty", text: "No changes." }));
    } else {
      body.replaceChildren(el("ul", { class: "files" }, files.map((f) => el("li", {},
        el("button", { type: "button", "data-path": f.path, onclick: () => open(f.path) },
          el("span", { class: `fmark m-${f.mark === "?" ? "new" : f.mark}`, text: markName(f.mark) }),
          el("span", { class: "path", text: f.path }),
          f.added || f.deleted ? el("span", { class: "count" },
            el("span", { class: "plus", text: `+${f.added}` }), " ", el("span", { class: "minus", text: `−${f.deleted}` }),
            el("span", { class: "sr-only", text: " lines" })) : null)))));
    }
    if (had) body.querySelector(`[data-path="${CSS.escape(had)}"]`)?.focus();
  }
  return {
    root,
    // update follows the session; active says the panel is in sight.
    update(x, active) {
      s = x;
      set(scope, s.fromStart ? "Since the session started" : "Not committed yet");
      if (!active) return;
      const k = `${s.touched}|${s.status}`;
      if (files === null || k !== last || Date.now() - at > 10000) {
        last = k;
        if (files === null) paint();
        load();
      }
    },
  };
}

function markName(m) {
  return { M: "changed", A: "added", "?": "new", D: "deleted", R: "renamed", U: "conflict" }[m] || "changed";
}

// diffView draws a diff a line at a time, with the numbers of the lines and,
// for a screen reader, whether each was added or removed.
function diffView(text) {
  const rows = [];
  let a = 0, b = 0;
  const line = (cls, la, lb, code, said) => el("div", { class: `dl ${cls}` },
    el("span", { class: "ln", text: la }), el("span", { class: "ln", text: lb }),
    el("code", {}, said ? el("span", { class: "sr-only", text: said }) : null, code || " "));
  for (const l of text.replace(/\n$/, "").split("\n")) {
    // The names of the file are above the diff already.
    if (!a && !b && /^(diff --git|index|---|\+\+\+) /.test(l)) continue;
    const hunk = l.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
    if (hunk) {
      a = +hunk[1];
      b = +hunk[2];
      rows.push(line("hunk", "", "", l));
    } else if (!a && !b || l.startsWith("\\")) {
      rows.push(line("meta", "", "", l));
    } else if (l.startsWith("+")) {
      rows.push(line("add", "", String(b), l.slice(1), `added, line ${b}: `));
      b++;
    } else if (l.startsWith("-")) {
      rows.push(line("del", String(a), "", l.slice(1), `removed, line ${a}: `));
      a++;
    } else {
      rows.push(line("", String(a), String(b), l.slice(1), `line ${b}: `));
      a++;
      b++;
    }
  }
  return el("div", { class: "diff", tabindex: "0", role: "region", "aria-label": "Diff" }, rows);
}

// On a phone the keyboard covers the page: the app takes the room that is
// left, so that the box stays above it.
const room = window.visualViewport;
function fit() {
  // Zoomed in with two fingers, the page keeps its size.
  if (room.scale > 1.01) return;
  document.documentElement.style.setProperty("--room", `${room.height}px`);
  document.documentElement.style.setProperty("--top", `${room.offsetTop}px`);
  // A keyboard that covers the page does not change the size styles ask for.
  document.body.classList.toggle("short", room.height <= 500);
}
if (room) {
  room.addEventListener("resize", fit);
  room.addEventListener("scroll", fit);
  fit();
}

// A new link opened in this tab changes only the hash: the page starts again
// with its token.
window.addEventListener("hashchange", () => {
  if (new URLSearchParams(location.hash.slice(1)).has("t")) location.reload();
  else render();
});
// Times are relative: they move on their own.
setInterval(update, 30000);
render();
