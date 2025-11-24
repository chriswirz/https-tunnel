const rows = document.getElementById("rows");
const empty = document.getElementById("empty");
const drop = document.getElementById("drop");
const picker = document.getElementById("picker");
const status = document.getElementById("status");

function humanSize(n) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : n.toFixed(1)) + " " + units[i];
}

// The folder being shown, as a slash separated path from the drop folder; "" is the top.
let cwd = decodeURIComponent(location.hash.slice(1));
window.onhashchange = () => { cwd = decodeURIComponent(location.hash.slice(1)); refresh(); };

const join = (dir, name) => (dir ? dir + "/" : "") + name;
const encodePath = (p) => p.split("/").map(encodeURIComponent).join("/");

function crumbs() {
  const nav = document.getElementById("crumbs");
  nav.replaceChildren();
  let acc = "";
  const add = (label, target) => {
    const a = document.createElement("a");
    a.href = "#" + encodePath(target);
    a.textContent = label;
    if (nav.childNodes.length) nav.append(" / ");
    nav.append(a);
  };
  add("Home", "");
  for (const seg of cwd ? cwd.split("/") : []) { acc = join(acc, seg); add(seg, acc); }
}

async function refresh() {
  crumbs();
  const res = await fetch("/api/files?path=" + encodeURIComponent(cwd));
  if (res.status === 401) { location.href = "/login"; return; }
  if (!res.ok) { status.textContent = (await res.json()).error; return; }
  const { files } = await res.json();
  rows.replaceChildren();
  empty.hidden = files.length > 0;
  for (const f of files) {
    const tr = document.createElement("tr");

    const name = document.createElement("td");
    const link = document.createElement("a");
    const full = join(cwd, f.name);
    link.href = f.dir ? "#" + encodePath(full) : "/files/" + encodePath(full);
    link.textContent = f.dir ? f.name + "/" : f.name;
    name.append(link);

    const size = document.createElement("td");
    size.textContent = f.dir ? "" : humanSize(f.size);

    const when = document.createElement("td");
    when.textContent = new Date(f.modified).toLocaleString();

    const actions = document.createElement("td");
    // The name opens the file in a tab when the browser can render it; this always saves it.
    if (!f.dir) {
      const save = document.createElement("a");
      save.href = link.href + "?download=1";
      save.textContent = "Download";
      actions.append(save, " ");
    }

    const del = document.createElement("button");
    del.className = "ghost";
    del.textContent = "Delete";
    del.onclick = () => remove(full);
    actions.append(del);

    tr.append(name, size, when, actions);
    rows.append(tr);
  }
}

async function remove(name) {
  if (!confirm(`Delete ${name}? Anything inside a folder is deleted with it.`)) return;
  const res = await fetch("/api/delete", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name }),
  });
  if (res.status === 401) { location.href = "/login"; return; }
  if (!res.ok) status.textContent = (await res.json()).error;
  refresh();
}

// --- upload queue ---
//
// Files upload one at a time, each in its own request, so one can be cancelled without losing the others. Each
// entry remembers the folder that was open when it was added, so browsing elsewhere does not move it.
const queueCard = document.getElementById("queue");
const queueRows = document.getElementById("queue-rows");
const clearDone = document.getElementById("clear-done");
const queue = [];
let active = null;

const STATE_LABEL = { queued: "Queued", uploading: "Uploading", done: "Done", canceled: "Canceled", failed: "Failed" };
const finished = (item) => !["queued", "uploading"].includes(item.state);

function enqueue(files) {
  for (const file of files) {
    const item = { file, dir: cwd, state: "queued", loaded: 0, message: "" };
    item.row = queueRow(item);
    queue.push(item);
    queueRows.append(item.row.tr);
  }
  renderQueue();
  next();
}

function queueRow(item) {
  const tr = document.createElement("tr");
  const name = document.createElement("td");
  name.textContent = join(item.dir, item.file.name);
  name.title = name.textContent;
  name.className = "qname";
  const size = document.createElement("td");
  size.textContent = humanSize(item.file.size);
  const state = document.createElement("td");
  const label = document.createElement("span");
  const bar = document.createElement("progress");
  bar.max = 100;
  state.append(label, bar);
  const actions = document.createElement("td");
  const cancel = document.createElement("button");
  cancel.className = "ghost";
  cancel.textContent = "Cancel";
  cancel.onclick = () => cancelItem(item);
  actions.append(cancel);
  tr.append(name, size, state, actions);
  return { tr, label, bar, cancel };
}

function paint(item) {
  const { tr, label, bar, cancel } = item.row;
  tr.className = "q-" + item.state;
  const pct = item.file.size ? Math.floor((item.loaded / item.file.size) * 100) : 0;
  label.textContent = item.state === "uploading" ? `${STATE_LABEL.uploading} ${pct}%`
    : STATE_LABEL[item.state] + (item.message ? ": " + item.message : "");
  bar.hidden = item.state !== "uploading";
  bar.value = pct;
  cancel.hidden = finished(item);
}

function renderQueue() {
  queue.forEach(paint);
  queueCard.hidden = queue.length === 0;
  const waiting = queue.filter((i) => i.state === "queued").length;
  const done = queue.filter((i) => i.state === "done").length;
  status.textContent = active ? `Uploading ${active.file.name}${waiting ? `, ${waiting} more queued` : ""}…`
    : done ? `Uploaded ${done} file${done === 1 ? "" : "s"}.` : "";
  clearDone.hidden = !queue.some(finished);
}

function cancelItem(item) {
  if (item.state === "queued") {
    item.state = "canceled";
    renderQueue();
  } else if (item.state === "uploading") {
    // Aborting drops the connection; the server sees the body break off and deletes its temporary file.
    item.xhr.abort();
  }
}

clearDone.onclick = () => {
  for (let i = queue.length - 1; i >= 0; i--) {
    if (finished(queue[i])) { queue[i].row.tr.remove(); queue.splice(i, 1); }
  }
  renderQueue();
};

// The reply body is JSON from this app, or an HTML error page from a proxy in front of it; show the status line
// for the latter rather than the page's markup.
function failure(xhr) {
  try { return JSON.parse(xhr.responseText).error; } catch {}
  return `${xhr.status} ${xhr.statusText || "error"}`.trim();
}

// XMLHttpRequest rather than fetch, because it is the one that reports upload progress.
function next() {
  if (active) return;
  const item = queue.find((i) => i.state === "queued");
  if (!item) { renderQueue(); return; }
  active = item;
  item.state = "uploading";

  const form = new FormData();
  form.append("files", item.file, item.file.name);
  const xhr = new XMLHttpRequest();
  item.xhr = xhr;
  xhr.open("POST", "/api/upload?path=" + encodeURIComponent(item.dir));
  xhr.upload.onprogress = (e) => { item.loaded = e.loaded * (item.file.size / (e.total || 1)); paint(item); };

  const settle = (state, message = "") => {
    item.state = state;
    item.message = message;
    item.xhr = null;
    active = null;
    renderQueue();
    if (state === "done" && item.dir === cwd) refresh();
    next();
  };
  xhr.onload = () => {
    if (xhr.status === 401) { location.href = "/login"; return; }
    if (xhr.status === 200) settle("done");
    else settle("failed", failure(xhr));
  };
  xhr.onerror = () => settle("failed", "connection lost");
  xhr.onabort = () => settle("canceled");
  xhr.send(form);
  renderQueue();
}

// Leaving the page would abandon the queue, so ask first.
window.addEventListener("beforeunload", (e) => { if (active) e.preventDefault(); });

picker.onchange = () => { enqueue(picker.files); picker.value = ""; };

for (const type of ["dragenter", "dragover"]) {
  drop.addEventListener(type, (e) => { e.preventDefault(); drop.classList.add("over"); });
}
for (const type of ["dragleave", "drop"]) {
  drop.addEventListener(type, (e) => { e.preventDefault(); drop.classList.remove("over"); });
}
drop.addEventListener("drop", (e) => enqueue(e.dataTransfer.files));

refresh();
