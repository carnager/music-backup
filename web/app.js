// SPDX-License-Identifier: GPL-3.0-only
"use strict";
const $ = (id) => document.getElementById(id);
const DAY = 86400;
const el = (tag, cls, text) => {
  const made = document.createElement(tag);
  if (cls) made.className = cls;
  if (text !== undefined) made.textContent = text;
  return made;
};
const ago = (seconds) => {
  const s = Math.max(0, Math.round(Date.now() / 1000 - seconds));
  if (s < 90) return "just now";
  if (s < 3600) return `${Math.round(s / 60)} minutes ago`;
  if (s < 2 * DAY) return `${Math.round(s / 3600)} hours ago`;
  return `${Math.round(s / DAY)} days ago`;
};
const when = (seconds) => {
  const d = new Date(seconds * 1000),
    now = new Date();
  const time = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  const days = Math.round((new Date(d.toDateString()) - new Date(now.toDateString())) / 864e5);
  if (days === 0) return `today ${time}`;
  if (days === -1) return `${d.getHours() < 12 ? "last night" : "yesterday"} ${time}`;
  if (days === 1) return `tomorrow ${time}`;
  return d.toLocaleDateString([], { weekday: "short", day: "numeric", month: "short" }) + ` ${time}`;
};
const snapWhen = (snap) => when(Date.parse(snap.time) / 1000);
const bytes = (n) => {
  if (n == null) return "–";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) {
    n /= 1000;
    i++;
  }
  return `${n.toFixed(n < 10 && i ? 1 : 0)} ${units[i]}`;
};

let S = null; // the last status
let busy = false; // something is under way
let note = null; // an error from the last button press
let timer = null;

async function post(path, body, signal) {
  const answer = await fetch(path, {
    method: "POST",
    signal,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body || {}),
  });
  const data = await answer.json().catch(() => ({}));
  if (!answer.ok) throw new Error(data.error || `${answer.status}`);
  return data;
}

// A button that does something; with confirm, the first press asks.
// Which button asks to be pressed again, until when: kept across redraws.
let armed = { key: "", until: 0 };

function button(label, cls, run, confirm, always, target = "") {
  const b = el("button", `act ${cls || ""}`, label);
  b.type = "button";
  b.disabled = busy && !always;
  const key = JSON.stringify([label, confirm, target]);
  const show = (on) => {
    b.textContent = on ? confirm : label;
    b.classList.toggle("confirm", on);
  };
  const isArmed = () => armed.key === key && Date.now() < armed.until;
  if (confirm && isArmed()) {
    show(true);
    setTimeout(() => show(false), armed.until - Date.now());
  }
  b.addEventListener("click", async () => {
    if (confirm && !isArmed()) {
      armed = { key, until: Date.now() + 6000 };
      show(true);
      setTimeout(() => {
        if (!isArmed()) show(false);
      }, 6100);
      return;
    }
    armed = { key: "", until: 0 };
    b.disabled = true;
    try {
      await run();
      note = null;
    } catch (error) {
      note = error.message;
    }
    await load();
  });
  return b;
}

// What needs a person, most urgent first; each with its buttons.
function problems(s) {
  const found = [];
  const daily = s.history.filter((e) => e.job === "daily");
  const lastDaily = daily[daily.length - 1];
  const lastGood = [...daily].reverse().find((e) => e.result === "ok");
  // Assume a nightly backup unless the built-in scheduler has a custom rule.
  const custom = s.schedule === "builtin" && s.settings.rules?.daily;
  const due = custom ? s.next.daily : lastGood?.time + DAY;
  const lateBy = due ? Date.now() / 1000 - due : 0;
  const backupNow = () => button("Back up now", "main", () => post("/api/jobs/daily"));
  const unlock = () => button("Clear stale locks", "", () => post("/api/unlock"), "Confirm removal");

  if (lastGood && lateBy > DAY / 2 && lastDaily.result === "ok") {
    found.push({
      level: lateBy > 1.5 * DAY ? "bad" : "warn",
      title: "Backup overdue",
      why: "Check the schedule and library mount, then run a backup.",
      buttons: [],
    });
  }
  if (s.snapshotsListed.error) {
    found.push({
      level: "bad",
      title: "Snapshot listing failed",
      why: "The snapshot list may be out of date.",
      error: s.snapshotsListed.error,
      buttons: [button("Refresh snapshots", "", () => post("/api/refresh"))],
    });
  } else if (lastGood && !s.snapshots.length && s.snapshotsListed.time >= lastGood.time && !s.running) {
    found.push({
      level: "bad",
      title: "No matching snapshots",
      why: "Check the repository, instance name and backup paths in Settings.",
      buttons: [],
    });
  }
  if (lastDaily?.result === "stopped") {
    found.push({
      level: "warn",
      title: "Backup stopped",
      why: "The last backup was cancelled.",
      buttons: [backupNow()],
    });
  }
  if (lastDaily && lastDaily.result === "skipped") {
    found.push({
      level: "bad",
      title: "Library unavailable",
      why: `${s.library} was empty on ${s.machine}, so nothing was backed up: an empty folder would look like an emptied library. Mount it, then back up.`,
      buttons: [backupNow()],
    });
  } else if (lastDaily && lastDaily.result === "failed") {
    const locked = /\block(?:ed|s)?\b/i.test(lastDaily.error || "");
    found.push({
      level: "bad",
      title: `The backup ${when(lastDaily.time)} failed`,
      why: locked
        ? "Check for other jobs using the repository before clearing stale locks."
        : "Details from the backup job",
      error: lastDaily.error,
      buttons: locked ? [unlock(), backupNow()] : [backupNow()],
    });
  }
  const lastOf = (job) => [...s.history].reverse().find((e) => e.job === job);
  const weekly = lastOf("weekly"),
    monthly = lastOf("monthly");
  if (weekly && weekly.result === "failed") {
    found.push({
      level: "warn",
      title: "Pruning old snapshots failed",
      why: "Check the error before retrying.",
      error: weekly.error,
      buttons: [button("Prune again", "", () => post("/api/jobs/weekly"), "Confirm pruning")],
    });
  }
  if (monthly && monthly.result === "failed" && !/^\d+ track\(s\) flagged$/.test(monthly.error || "")) {
    found.push({
      level: "bad",
      title: "Full check failed",
      why: "Review the check log before trying again.",
      error: monthly.error,
      buttons: [button("Check again", "", () => post("/api/jobs/monthly"))],
    });
  }
  const flagged = s.flagged || [];
  if (flagged.length) {
    const changed = flagged.filter((f) => f.kind === "changed").length;
    const unreadable = flagged.length - changed;
    const parts = [];
    if (changed) parts.push(`${changed} track${changed > 1 ? "s" : ""} with changed audio`);
    if (unreadable) parts.push(`${unreadable} unreadable`);
    found.push({
      level: "warn",
      title: parts.join(" and "),
      why: "Review these files before accepting a new rip or restoring a clean copy.",
      files: flagged,
      buttons: [],
    });
  }
  return found;
}

const lastClean = (s) => (s.snapshots || []).find((x) => x.tags.includes("ok"));
const short = (s, path) => (path === s.library ? "the whole library" : path.slice(s.library.length + 1));

let flagLimit = 20;
function renderTasks(s, list) {
  const todo = $("todo");
  todo.replaceChildren();
  const clean = lastClean(s);
  for (const p of list) {
    const task = el("div", `task ${p.level}`);
    task.append(el("h2", "", p.title), el("p", "", p.why));
    if (p.error) task.append(el("pre", "error", p.error));
    if (p.buttons.length) {
      const row = el("div", "buttons");
      row.append(...p.buttons);
      task.append(row);
    }
    for (const f of (p.files || []).slice(0, flagLimit)) {
      const file = el("div", "file");
      file.append(
        el("div", "kind", f.kind === "changed" ? "Audio changed" : "Cannot be read"),
        el("div", "path", short(s, f.path)),
      );
      if (f.why) file.append(el("p", "", f.why));
      const row = el("div", "buttons");
      if (clean) {
        row.append(
          button(
            `Put back the version from ${snapWhen(clean)}`,
            "",
            () => post("/api/restore", { path: f.path, snapshot: clean.id, into: "library" }),
            "Yes, replace this file",
            false,
            [f.path, clean.id],
          ),
        );
      }
      if (f.kind === "changed") {
        row.append(
          button(
            "Accept folder changes",
            "",
            () => post("/api/accept", { path: f.path }),
            "Confirm folder changes",
            false,
            f.path,
          ),
        );
      }
      file.append(row);
      task.append(file);
    }
    if (p.files?.length > flagLimit) {
      const more = el("button", "link", "Show more tracks (" + (p.files.length - flagLimit) + " remaining)");
      more.onclick = () => {
        flagLimit += 50;
        renderTasks(S, problems(S));
      };
      task.append(more);
    }
    if ((p.files || []).some((f) => f.kind === "changed")) {
      task.append(el("p", "", "Accepting changes updates checksums for every changed track in that folder."));
    }
    todo.append(task);
  }
}

function renderNow(s) {
  const box = $("now");
  box.replaceChildren();
  const r = s.running;
  if (!r) return;
  const now = el("div", "now");
  const head = el("div", "head");
  head.append(
    el("b", "", r.title),
    el("span", "muted", `started ${ago(r.started)}`),
    button("Stop", "", () => post("/api/stop"), "Confirm stop", true, r.id),
  );
  const step = el(
    "div",
    "step",
    [r.step, r.detail, r.percent >= 0 ? r.percent + "%" : ""].filter(Boolean).join(" · "),
  );
  const bar = el("div", r.percent >= 0 ? "bar" : "bar unknown");
  const fill = el("i");
  fill.style.width = `${Math.max(0, r.percent)}%`;
  bar.append(fill);
  now.append(head, step, bar);
  if (view === "activity" && r.steps?.length) now.append(el("pre", "", logText(r)));
  box.append(now);
}

function renderNote(s) {
  const box = $("note");
  box.replaceChildren();
  if (note) {
    box.append(el("div", "note bad", note));
    return;
  }
  // What the last action from here did, for a while after.
  const last = [...s.history].reverse()[0];
  if (
    !s.running &&
    last &&
    !["daily", "weekly", "monthly"].includes(last.job) &&
    Date.now() / 1000 - last.time < 15 * 60
  ) {
    const text =
      last.result === "ok"
        ? `Done: ${last.detail || names[last.job] || last.job}.`
        : last.result === "stopped"
          ? `Stopped: ${names[last.job] || last.job}.`
          : `Failed: ${last.error || last.job}`;
    box.append(el("div", `note ${last.result === "ok" ? "ok" : "bad"}`, text));
  }
}

function nightOf(entries) {
  if (!entries.length) return "";
  if (
    entries.some((e) => e.result === "ok" && ((e.checksums || {}).changed || (e.checksums || {}).unreadable))
  )
    return "flag";
  if (entries.some((e) => e.result === "ok")) return "ok";
  return "bad";
}

const names = {
  daily: "Backup",
  weekly: "Pruning",
  monthly: "Full check",
  restore: "Restore",
  accept: "New audio kept",
  "mark-clean": "Marked clean",
  unlock: "Locks cleared",
};

function renderSettings(s) {
  const cfg = s.settings,
    policy = s.policy,
    tools = cfg.versions;
  const listed = s.snapshotsListed;
  const schedule =
    s.schedule === "builtin"
      ? [
          ["Scheduler", "Built in"],
          ["Server time", cfg.zone],
          ["Backup", cfg.rules?.daily || `Daily at ${cfg.times.daily}`],
          ["Pruning", cfg.rules?.weekly || `Sunday at ${cfg.times.weekly}`],
          ["Full check", cfg.rules?.monthly || `First of month at ${cfg.times.monthly}`],
        ]
      : [
          ["Scheduler", "External"],
          ["Server time", cfg.zone],
        ];
  const groups = [
    [
      "Collection",
      [
        ["Instance", s.instance],
        ["Music", s.library],
        ["Checksums", s.checksums],
        ["State and logs", cfg.stateDir],
        ["Restore folder", s.restoreDir],
        ["Required mount", s.requiredMount || "None"],
      ],
    ],
    [
      "Repository",
      [
        ["Destination", s.repository],
        ["Password", cfg.passwordSource, cfg.passwordSource === "No password"],
        [
          "Last listing",
          listed.error ? "Failed" : listed.time ? `Successful · ${when(listed.time)}` : "Pending",
          !!listed.error,
        ],
        ["Retention", `${policy.daily} daily, ${policy.weekly} weekly, ${policy.monthly} monthly`],
        ["Data verified", `${policy.checkPercent}% per full check`],
        ["Missing paths allowed", `${policy.maxMissing}%`],
      ],
    ],
    [
      "Schedule and alerts",
      [
        ...schedule,
        ["Notifications", cfg.notifications ? "ntfy" : "Off"],
        ["Remote timestamp", cfg.watcher ? "Enabled" : "Off"],
      ],
    ],
    [
      "Runtime",
      [
        ["Music backup", tools.app],
        ["Listening on", cfg.listen],
        ["Hash workers", policy.workers],
        ["Restic", tools.restic, tools.restic === "Unavailable"],
        ["FFmpeg", tools.ffmpeg, tools.ffmpeg === "Unavailable"],
        ["SSH", tools.ssh],
      ],
    ],
  ];
  $("settings-grid").replaceChildren(
    ...groups.map(([heading, rows]) => {
      const group = el("div", "card"),
        list = el("dl");
      for (const [label, value, warning] of rows) {
        const row = el("div");
        row.append(el("dt", "", label), el("dd", warning ? "attention" : "", value));
        list.append(row);
      }
      group.append(el("h3", "", heading), list);
      return group;
    }),
  );
}

const paths = {
  grid: "M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z",
  pulse: "M2 12h5l3-9 4 18 3-9h5",
  restore: "M3 4v6h6 M3.5 10a9 9 0 1 1 1 7 M12 7v5l3 2",
  settings:
    "M3 7h3m5 0h10M3 17h10m5 0h3 M11 7a2.5 2.5 0 1 1-5 0 2.5 2.5 0 1 1 5 0 M18 17a2.5 2.5 0 1 1-5 0 2.5 2.5 0 1 1 5 0",
  refresh: "M21 4v6h-6 M3 20v-6h6 M4 8a9 9 0 0 1 16-1l1 3M3 14l1 3a9 9 0 0 0 16-1",
  search: "M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0m-2 5 6 6",
  daily: "M12 17V3m-6 6 6-6 6 6M4 15v5h16v-5",
  weekly: "M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7",
  monthly: "M12 2 3 6v5q0 7 9 11 9-4 9-11V6Z M8 12l3 3 5-6",
  track: "M9 17V5l11-2v12 M9 17c0 4-7 5-7 1s7-5 7-1 M20 15c0 4-7 5-7 1s7-5 7-1",
  disk: "M3 14l3-10h12l3 10v6H3zM3 14h18m-5 3h1",
  layers: "M2 7l10-5 10 5-10 5z M2 12l10 5 10-5M2 17l10 5 10-5",
  plus: "M12 4v16M4 12h16",
  down: "M6 9l6 6 6-6",
  right: "M9 6l6 6-6 6",
  folder: "M2 5h8l2 3h10v12H2z",
  file: "M5 2h9l5 5v15H5z M14 2v6h5",
  warn: "M12 3 2 21h20zM12 10v4m0 3v.2",
  dark: "M21 14A9 9 0 0 1 10 3a9 9 0 1 0 11 11Z",
  light: "M16 12a4 4 0 1 1-8 0 4 4 0 1 1 8 0M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1 1m12 12 1 1M5 19l1-1M18 6l1-1",
  auto: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0M12 3v18",
};
function icon(name, size = 18) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  for (const [k, v] of Object.entries({
    width: size,
    height: size,
    viewBox: "0 0 24 24",
    stroke: "currentColor",
    fill: "none",
    "stroke-width": 1.8,
    "stroke-linecap": "round",
    "stroke-linejoin": "round",
    "aria-hidden": true,
  }))
    svg.setAttribute(k, v);
  const path = document.createElementNS(svg.namespaceURI, "path");
  path.setAttribute("d", paths[name] || paths.pulse);
  svg.append(path);
  return svg;
}
document.querySelectorAll("[data-icon]").forEach((b) => b.prepend(icon(b.dataset.icon)));
const media = matchMedia("(prefers-color-scheme: dark)");
const themes = ["auto", "light", "dark"];
let theme = "auto";
try {
  theme = localStorage.getItem("theme") || "auto";
} catch {}
function setTheme() {
  document.documentElement.dataset.theme = theme === "auto" ? (media.matches ? "dark" : "light") : theme;
  $("theme").replaceChildren(
    icon(theme),
    { auto: "System theme", light: "Light mode", dark: "Dark mode" }[theme],
  );
}
$("theme").onclick = () => {
  theme = themes[(themes.indexOf(theme) + 1) % themes.length];
  try {
    localStorage.setItem("theme", theme);
  } catch {}
  setTheme();
};
media.addEventListener("change", setTheme);
setTheme();

let view;
function navigate() {
  const tabs = [...document.querySelectorAll("nav a")];
  const active = tabs.find((a) => a.hash === location.hash) || tabs[0];
  tabs.forEach((a) => a.removeAttribute("aria-current"));
  active.setAttribute("aria-current", "page");
  view = active.hash.slice(1);
  document.querySelectorAll("main>section").forEach((panel) => (panel.hidden = panel.id !== view));
  $("heading").textContent = active.textContent;
  document.title = active.textContent + " · Music backup";
  armed.key = "";
  if (view !== "restore") cancelBrowse();
  if (S) render(S);
  window.scrollTo(0, 0);
}

const jobName = (e) => names[e.job] || e.job;
function result(e) {
  if (e.result !== "ok")
    return [
      e.result === "failed" ? "bad" : "warn",
      { failed: "Failed", skipped: "Skipped", stopped: "Stopped" }[e.result] || e.result,
    ];
  if (e.checksums?.changed || e.checksums?.unreadable) return ["warn", "Flagged"];
  return ["ok", "Success"];
}
function tag(e) {
  const [tone, label] = result(e);
  return el("span", "tag " + tone, label);
}
function jobRow(e) {
  const text = el("div");
  text.append(el("b", "", jobName(e)), el("small", "", when(e.time)));
  return [icon(e.job), text, tag(e)];
}

function overview(s) {
  const daily = s.history.filter((e) => e.job === "daily");
  const good = daily.findLast((e) => e.result === "ok");
  const list = problems(s);
  renderTasks(s, list);
  const tone = list.some((p) => p.level === "bad") ? "bad" : list.length ? "warn" : !good ? "neutral" : "ok";
  $("hero").className = "hero " + tone;
  $("health").replaceChildren(icon(list.length ? "warn" : good ? "monthly" : "track", 20), "Backup status");
  $("verdict").textContent = list.length
    ? "Review needed"
    : good
      ? "Backup up to date"
      : s.running?.job === "daily"
        ? "First backup running"
        : "Ready for a backup";
  const next = s.next.daily;
  $("last").textContent =
    (good ? "Last backup " + when(good.time) : "No successful backup recorded here.") +
    (next ? " · Next " + when(next) : "");
  const lastSnap = s.snapshots[0];
  const metrics = [
    ["track", "Tracks", good?.checksums?.files?.toLocaleString() ?? "–"],
    ["disk", "Snapshot size", bytes(lastSnap?.bytes)],
    ["layers", "Snapshots", s.snapshots.length.toLocaleString()],
    ["plus", "Last added", good?.backup?.added || bytes(lastSnap?.added)],
  ];
  $("metrics").replaceChildren(
    ...metrics.map(([symbol, label, value]) => {
      const box = el("div", "metric"),
        title = el("div", "metric-title");
      title.append(icon(symbol, 17), label);
      box.append(title, el("b", "", value));
      return box;
    }),
  );
  historyStrip(daily);
  const recent = s.history.slice(-4).reverse();
  $("recent").replaceChildren(
    ...recent.map((e) => {
      const row = el("div", "item");
      row.append(...jobRow(e));
      return row;
    }),
  );
  if (!recent.length) $("recent").append(el("div", "empty", "No jobs recorded yet."));
  $("schedule").textContent = s.schedule === "builtin" ? "Built in" : "External";
  $("upcoming").replaceChildren(
    ...["daily", "weekly", "monthly"].map((job) => {
      const row = el("div", "item"),
        text = el("div");
      text.append(
        el("b", "", names[job]),
        el("small", "", s.next[job] ? when(s.next[job]) : s.schedule === "builtin" ? "Off" : "Next run unknown"),
      );
      row.append(icon(job), text);
      return row;
    }),
  );
  const repo = el("div", "item");
  repo.append(icon("disk"), el("div", "", "Repository"), el("span", "muted", s.repository));
  $("upcoming").append(repo);
}

function historyStrip(daily) {
  const days = [],
    now = new Date();
  const describe = (entries) => (entries.length ? entries.map((e) => result(e)[1]).join(", ") : "No run");
  for (let back = 59; back >= 0; back--) {
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate() - back);
    const end = new Date(now.getFullYear(), now.getMonth(), now.getDate() - back + 1);
    const entries = daily.filter((e) => e.time * 1000 >= start && e.time * 1000 < end);
    const cell = el("span", "night " + nightOf(entries));
    const label =
      start.toLocaleDateString([], { weekday: "short", day: "numeric", month: "short" }) +
      " · " +
      describe(entries);
    cell.title = label;
    cell.setAttribute("aria-label", label);
    cell.tabIndex = back === 0 ? 0 : -1;
    cell.onclick =
      cell.onmouseenter =
      cell.onfocus =
        () => {
          $("day-info").textContent = label;
        };
    cell.onkeydown = (e) => {
      if (e.key === "ArrowLeft" || e.key === "ArrowRight") {
        e.preventDefault();
        (e.key === "ArrowLeft" ? cell.previousElementSibling : cell.nextElementSibling)?.focus();
      }
    };
    days.push(cell);
  }
  const backedUp = days.filter((d) => d.classList.contains("ok") || d.classList.contains("flag")).length;
  const reset = () => {
    $("day-info").textContent = "Backed up on " + backedUp + " of 60 days";
  };
  $("nights").onmouseleave = reset;
  $("nights").onfocusout = reset;
  $("nights").replaceChildren(...days);
  reset();
}

function logText(e) {
  const lines = (e.steps || []).map(
    (step) => new Date(step.time * 1000).toLocaleTimeString() + "  " + step.message,
  );
  if (e.time) lines.push(new Date(e.time * 1000).toLocaleString() + "  " + result(e)[1]);
  if (e.checksums) {
    const c = e.checksums;
    lines.push(
      `${c.files} tracks · ${c.hashed} hashed · ${c.new} new · ${c.retagged} retagged · ${c.gone} removed`,
      `${c.changed} changed · ${c.unreadable} unreadable`,
    );
  }
  if (e.backup)
    lines.push(
      `Snapshot ${e.backup.snapshot} · ${e.backup.processed} processed · ${e.backup.added} added · ${e.backup.took}`,
    );
  for (const f of e.flagged || []) lines.push(f.kind + "  " + f.path);
  if (e.detail) lines.push(e.detail);
  if (e.error) lines.push(e.error);
  return lines.join("\n");
}

let runLimit = 20;
$("filter").onchange = () => {
  runLimit = 20;
  activity(S);
};
function activity(s) {
  const runs = $("runs"),
    filter = $("filter").value;
  const open = new Set([...runs.querySelectorAll("details[open]")].map((d) => d.dataset.key));
  const history = s.history.filter((e) => !filter || e.job === filter || e.result === filter).reverse();
  runs.replaceChildren();
  history.slice(0, runLimit).forEach((e) => {
    const row = el("details"),
      summary = el("summary");
    row.dataset.key = [e.job, e.time, e.result].join("-");
    row.open = open.has(row.dataset.key);
    summary.append(...jobRow(e), icon("down"));
    row.append(summary, el("pre", "", logText(e)));
    runs.append(row);
  });
  if (!history.length) runs.append(el("p", "empty", "No matching runs."));
  if (history.length > runLimit) {
    const more = el("button", "link", "Show more runs");
    more.onclick = () => {
      runLimit += 30;
      activity(S);
    };
    runs.append(more);
  }
  const policy = s.policy;
  const jobs = [
    [
      "Full check",
      `Hash every track and verify ${policy.checkPercent}% of the repository.`,
      button("Run check", "", () => post("/api/jobs/monthly")),
    ],
    [
      "Prune old snapshots",
      `Keep ${policy.daily} daily, ${policy.weekly} weekly and ${policy.monthly} monthly snapshots for this instance. Legacy snapshots stay untouched.`,
      button("Prune", "", () => post("/api/jobs/weekly"), "Confirm pruning"),
    ],
    [
      "Clear stale locks",
      "Remove stale Restic locks across the repository after an interrupted run.",
      button("Clear locks", "", () => post("/api/unlock"), "Confirm removal"),
    ],
  ];
  $("actions").replaceChildren(
    ...jobs.map(([name, desc, b]) => {
      const row = el("div", "action"),
        text = el("div");
      text.append(el("b", "", name), el("small", "", desc));
      row.append(text, b);
      return row;
    }),
  );
}

let checking = false;
async function diagnose() {
  checking = true;
  $("doctor").firstChild.textContent = "Checking…";
  clearTimeout(timer);
  timer = setTimeout(load, 1500);
  const list = $("checks");
  list.replaceChildren(el("p", "empty", "Running diagnostics…"));
  try {
    const checks = await post("/api/doctor");
    list.replaceChildren(
      ...checks.map((check) => {
        const row = el("div", "item"),
          text = el("div");
        text.append(el("b", "", check.name), el("small", "", check.detail));
        row.append(
          text,
          el("span", "tag " + { FAIL: "bad", WARN: "warn", OK: "ok" }[check.level], check.level),
        );
        return row;
      }),
    );
  } catch (error) {
    list.replaceChildren(el("p", "attention", error.message));
  } finally {
    checking = false;
  }
}

let snapshot = "",
  folder = "",
  selected = "",
  browserRequest = null,
  listing = null;
function cancelBrowse() {
  browserRequest?.abort();
  browserRequest = null;
}
function restoreView(s) {
  const select = $("rsnap");
  $("refresh-snaps").replaceChildren(button("Refresh list", "", () => post("/api/refresh")));
  $("snapshot-error").textContent = s.snapshotsListed.error || "";
  if (!s.snapshots.some((snap) => snap.id === snapshot)) {
    snapshot = lastClean(s)?.id || s.snapshots[0]?.id || "";
    folder = s.library;
    listing = null;
    selected = "";
    cancelBrowse();
    $("query").value = "";
    document.querySelector("[value=folder]").checked = true;
  }
  const ids = s.snapshots.map((snap) => snap.id).join();
  if (select.dataset.ids !== ids) {
    select.dataset.ids = ids;
    select.replaceChildren(
      ...s.snapshots.map((snap) => {
        const label = snap.tags.includes("ok")
          ? "Clean"
          : snap.tags.includes("audio-changed")
            ? "Flagged"
            : "Unchecked";
        return new Option(
          `${new Date(snap.time).toLocaleString()} · ${label} · ${snap.id.slice(0, 8)}`,
          snap.id,
        );
      }),
    );
  }
  select.value = snapshot;
  select.disabled = !snapshot || !!browserRequest;
  $("restore-body").hidden = !snapshot;
  const snap = s.snapshots.find((item) => item.id === snapshot);
  $("snapshot-info").textContent = snap
    ? `${bytes(snap.bytes)} · ${bytes(snap.added)} added`
    : "No snapshots available for this collection.";
  $("mark").replaceChildren();
  if (!snap) return;
  if (!snap.tags.includes("ok")) {
    $("snapshot-info").append(
      el("small", "attention", "Audio not verified. Inspect a separate copy before overwriting files."),
    );
    $("mark").append(
      button(
        "Mark clean",
        "",
        () => post("/api/snapshots/" + snap.id + "/clean"),
        "Confirm clean",
        false,
        snap.id,
      ),
    );
  }
  if (!listing && !browserRequest) {
    if (!busy) browse(folder);
    else $("entries").replaceChildren(el("p", "empty", "Waiting for the current job to finish…"));
  }
  destination();
}

$("rsnap").onchange = (e) => {
  snapshot = e.target.value;
  selected = "";
  listing = null;
  folder = S.library;
  $("query").value = "";
  document.querySelector("[value=folder]").checked = true;
  restoreView(S);
};
$("search").onsubmit = (e) => {
  e.preventDefault();
  browse(folder, $("query").value.trim());
};
$("query").onsearch = () => {
  if (!$("query").value && listing?.query) browse(folder);
};
document.querySelectorAll("[name=into]").forEach(
  (radio) =>
    (radio.onchange = () => {
      armed.key = "";
      destination();
    }),
);

async function browse(path, query = "") {
  if (browserRequest || !snapshot) return;
  const request = new AbortController();
  browserRequest = request;
  clearTimeout(timer);
  timer = setTimeout(load, 1500);
  folder = path;
  listing = null;
  selected = "";
  armed.key = "";
  $("rsnap").disabled = true;
  $("query").value = query;
  $("crumbs").replaceChildren();
  $("file-count").textContent = "";
  $("go").replaceChildren();
  const cancel = el("button", "link", "Cancel");
  cancel.onclick = () => request.abort();
  $("entries").replaceChildren(
    el("p", "empty", query ? "Searching the snapshot…" : "Reading folder…"),
    cancel,
  );
  try {
    const data = await post("/api/browse", { snapshot, path, query }, request.signal);
    if (request !== browserRequest) return;
    listing = { ...data, query };
    drawEntries();
  } catch (error) {
    if (request !== browserRequest) return;
    listing = { error: true, query };
    const retry = el("button", "link", "Try again");
    retry.onclick = () => browse(path, query);
    $("entries").replaceChildren(
      el("p", "empty", request.signal.aborted ? "Cancelled" : error.message),
      retry,
    );
  } finally {
    if (request === browserRequest) {
      browserRequest = null;
      $("rsnap").disabled = false;
      destination();
    }
  }
}

function drawEntries() {
  const lib = S.library;
  const crumb = (name, path) => {
    const b = el("button", "link", name);
    b.onclick = () => browse(path);
    return b;
  };
  const crumbs = $("crumbs");
  crumbs.replaceChildren(crumb("Library", lib));
  let path = lib;
  for (const part of folder
    .slice(lib.length + 1)
    .split("/")
    .filter(Boolean)) {
    path += "/" + part;
    crumbs.append("/", crumb(part, path));
  }
  if (listing.query) crumbs.append("/", "Search results");
  const entries = $("entries");
  entries.replaceChildren();
  entries.scrollTop = 0;
  const count = listing.entries.length;
  $("file-count").textContent = listing.truncated
    ? "First 500 matches"
    : count + (count === 1 ? " item" : " items");
  if (!count)
    entries.append(
      el(
        "p",
        "empty",
        listing.query ? "No matches. Choose a folder above to clear the search." : "Empty folder",
      ),
    );
  function appendPage(start) {
    for (const entry of listing.entries.slice(start, start + 100)) {
      const dir = entry.type === "dir",
        row = el("button", "entry");
      row.append(
        icon(dir ? "folder" : "file"),
        el("span", "", entry.path.slice(folder.length + 1)),
        dir ? icon("right", 16) : el("small", "", bytes(entry.size)),
      );
      row.onclick = () => {
        if (dir) {
          browse(entry.path);
          return;
        }
        armed.key = "";
        entries.querySelector(".selected")?.classList.remove("selected");
        selected = entry.path;
        row.classList.add("selected");
        destination();
      };
      entries.append(row);
    }
    if (start + 100 < count) {
      const more = el("button", "link", "Show more");
      more.onclick = () => {
        more.remove();
        appendPage(start + 100);
      };
      entries.append(more);
    }
  }
  appendPage(0);
}

function destination() {
  const box = $("go");
  box.replaceChildren();
  if (!listing || listing.error || !snapshot) return;
  if (listing.query && !selected) {
    box.append(el("p", "", "Choose a file or open a folder from the results."));
    return;
  }
  const path = selected || folder;
  const into = document.querySelector("[name=into]:checked").value;
  const overwrite = into === "library";
  const label = selected ? "file" : path === S.library ? "library" : "folder";
  const summary = el("div");
  summary.append(
    el("b", "", short(S, path)),
    el("small", "", overwrite ? "Replace files in " + path : "Copy to " + S.restoreDir + path),
  );
  const payload = { path, snapshot, into };
  box.append(
    summary,
    button(
      "Restore " + label,
      overwrite ? "danger" : "main",
      () => post("/api/restore", payload),
      overwrite ? "Confirm overwrite" : label === "library" ? "Restore entire library" : null,
      false,
      payload,
    ),
  );
}

function render(s) {
  S = s;
  busy = !!s.running;
  $("machine").textContent = s.machine;
  $("instance").textContent = s.instance + " / " + s.machine;
  $("version").textContent =
    "v" +
    s.settings.versions.app +
    " · " +
    new Date(s.generated * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  const backup = button("Back up now", "main", () => post("/api/jobs/daily"));
  backup.prepend(icon("daily", 16));
  $("primary").replaceChildren(backup);
  renderNow(s);
  renderNote(s);
  if (view === "overview") overview(s);
  if (view === "activity") activity(s);
  if (view === "restore") restoreView(s);
  if (view === "settings") {
    renderSettings(s);
    const check = button(checking ? "Checking…" : "Run diagnostics", "", diagnose);
    check.disabled = busy || checking;
    $("doctor").replaceChildren(check);
  }
}

let loadID = 0;
async function load() {
  const id = ++loadID;
  clearTimeout(timer);
  try {
    const response = await fetch("/api/status", { cache: "no-store" });
    if (!response.ok) throw new Error(response.status);
    const s = await response.json();
    if (id !== loadID) return;
    render(s);
    $("offline").hidden = true;
    $("dot").classList.add("online");
  } catch (error) {
    if (id !== loadID) return;
    $("offline").hidden = false;
    $("offline").textContent =
      "Could not refresh status. Displayed information may be out of date. " + error.message;
    $("dot").classList.remove("online");
  }
  timer = setTimeout(load, busy || checking || browserRequest ? 2000 : 60000);
}
$("reload").onclick = load;

window.addEventListener("hashchange", navigate);
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) load();
});
navigate();
load();
