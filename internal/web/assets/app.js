// lucy's phone-first page. Everything shown from the API is set with textContent, never as markup:
// questions, goals and run output are untrusted text.
"use strict";

let csrf = "";
let attachToken = 0;

const $ = (id) => document.getElementById(id);

function el(tag, text, cls) {
  const e = document.createElement(tag);
  if (text !== undefined && text !== null) e.textContent = String(text);
  if (cls) e.className = cls;
  return e;
}

function showError(msg) {
  $("error").textContent = msg || "";
}

async function post(path, body, withCsrf) {
  const headers = { "Content-Type": "application/json" };
  if (withCsrf) headers["X-Lucy-CSRF"] = csrf;
  const resp = await fetch(path, { method: "POST", headers, credentials: "same-origin", body: JSON.stringify(body) });
  let data = null;
  try { data = await resp.json(); } catch (_) { data = null; }
  return { status: resp.status, data };
}

const UNAVAILABLE = "lucy is not answering right now; reload to try again";

let rpcID = 0;
async function rpc(method, params) {
  const { status, data } = await post("/rpc/v1", { jsonrpc: "2.0", id: ++rpcID, method, params: params || {} }, true);
  if (status === 401) {
    const session = await start();
    if (session === "unpaired") throw new Error("this browser is no longer paired");
    if (session === "unavailable") throw new Error(UNAVAILABLE);
    throw new Error("try again");
  }
  if (!data) throw new Error("the daemon did not answer");
  if (data.error) throw new Error(data.error.message + (data.error.data && data.error.data.help ? ": " + data.error.data.help : ""));
  return data.result;
}

async function start() {
  attachToken++;
  const resp = await fetch("/web/v1/session", { credentials: "same-origin" });
  if (resp.status === 503) {
    showError(UNAVAILABLE);
    return "unavailable";
  }
  if (resp.status !== 200) {
    csrf = "";
    $("app").hidden = true;
    $("pair").hidden = false;
    $("who").textContent = "";
    return "unpaired";
  }
  const s = await resp.json();
  csrf = s.csrf;
  $("who").textContent = s.name + " (" + s.scopes.join(", ") + ")";
  $("pair").hidden = true;
  $("app").hidden = false;
  show("decisions");
  return "paired";
}

async function pair() {
  $("pair-error").textContent = "";
  const code = $("code").value.trim();
  if (!code) return;
  const { status, data } = await post("/web/v1/pair", { code }, false);
  if (status !== 200) {
    $("pair-error").textContent = (data && data.error && data.error.message) || "the code did not pair";
    return;
  }
  $("code").value = "";
  await start();
}

async function forget() {
  await post("/web/v1/forget", {}, true);
  await start();
}

async function show(view) {
  attachToken++;
  showError("");
  const root = $("view");
  root.replaceChildren(el("p", "loading…", "muted"));
  try {
    if (view === "decisions") await showDecisions(root);
    else if (view === "runs") await showRuns(root);
    else await showStatus(root);
  } catch (e) {
    root.replaceChildren();
    showError(e.message);
  }
}

async function showDecisions(root) {
  const [qs, ds] = await Promise.all([rpc("questions.list"), rpc("decisions.list", { all: false })]);
  const items = [];
  for (const q of qs.questions) {
    const card = el("article", null, "card");
    card.append(el("h3", q.org + "/" + q.flight + " asks"), el("p", q.question, "untrusted"));
    const box = el("textarea");
    box.maxLength = 4096;
    box.rows = 3;
    const send = el("button", "Answer");
    send.type = "button";
    send.addEventListener("click", () => act(() => rpc("questions.answer", { flight: q.flight, answer: box.value })));
    card.append(box, send);
    if (q.proposal_id && !q.proposal_truncated) {
      card.append(el("p", "Suggested by " + q.proposed_by + ": " + q.proposed, "untrusted"));
      const accept = el("button", "Answer with the suggestion");
      accept.type = "button";
      accept.addEventListener("click", () => act(() => rpc("questions.answer",
        { flight: q.flight, accept_proposal: q.proposal_id, question_sha256: q.question_sha256 })));
      card.append(accept);
    }
    items.push(card);
  }
  for (const d of ds.decisions) {
    if (d.kind !== "merge") continue;
    const card = el("article", null, "card");
    card.append(el("h3", d.scope), el("p", d.summary, "untrusted"));
    const approve = el("button", "Approve the merge");
    approve.type = "button";
    approve.addEventListener("click", () => act(() => rpc("flights.approve", { flight: d.subject })));
    card.append(approve);
    items.push(card);
  }
  root.replaceChildren(...(items.length ? items : [el("p", "Nothing waits on you.", "muted")]));
}

async function act(fn) {
  showError("");
  try {
    await fn();
    await show("decisions");
  } catch (e) {
    showError(e.message);
  }
}

async function showRuns(root) {
  const live = new Map();
  let recent = [];
  let after = 0;
  for (let i = 0; i < 50; i++) {
    const page = await rpc("runs.list", { after, limit: 500 });
    for (const r of page.runs) {
      if (r.state === "queued" || r.state === "leased") live.set(r.position, r);
    }
    recent = recent.concat(page.runs).slice(-100);
    after = page.next;
    if (!page.more) break;
  }
  const kept = new Map(recent.map((r) => [r.position, r]));
  for (const [pos, r] of live) kept.set(pos, r);
  const runs = [...kept.values()].sort((a, b) => b.position - a.position);
  const list = el("ul", null, "runs");
  for (const r of runs) {
    const li = el("li");
    const b = el("button", r.org + "/" + r.run + "  " + r.state + (r.asking ? ", asking" : ""));
    b.type = "button";
    b.addEventListener("click", () => attach(r.org + "/" + r.run));
    li.append(b);
    if (r.routing) li.append(el("p", pilotSetting(r.routing.setting) + " (" + r.routing.reason.replaceAll("_", " ") + ")"));
    if (r.escalated) li.append(el("p", "Retry at the strongest setting"));
    list.append(li);
  }
  root.replaceChildren(runs.length ? list : el("p", "No runs yet.", "muted"));
}

async function attach(run) {
  const token = ++attachToken;
  const root = $("view");
  const log = el("ol", null, "log");
  const state = el("p", "attaching…", "muted");
  root.replaceChildren(el("h3", run), state, log);
  let after = 0;
  while (token === attachToken) {
    let page;
    try {
      page = await rpc("attach.read", { run, after_seq: after, wait_ms: 10000 });
    } catch (e) {
      showError(e.message);
      return;
    }
    if (token !== attachToken) return;
    for (const e of page.events) {
      log.append(el("li", new Date(e.time).toLocaleTimeString() + " " + e.kind + ": " + (e.text || ""), "untrusted"));
    }
    after = page.next;
    state.textContent = page.state + (page.asking ? ", asking: " + page.question : "");
    if (page.final) {
      state.textContent = "ended: " + page.state + (page.reason ? ": " + page.reason : "");
      return;
    }
  }
}

function pilotSetting(setting) {
  return setting ? `${setting.harness} ${setting.version} / ${setting.model} / ${setting.effort}` : "unknown";
}

async function showStatus(root) {
  const st = await rpc("status.get");
  const dl = el("dl");
  for (const [k, v] of [["version", st.server_version], ["started", st.started_at], ["events", st.event_head]]) {
    dl.append(el("dt", k), el("dd", v));
  }
  root.replaceChildren(dl);
  if (st.resources) showResources(root, st.resources);
  if (st.routing_usage?.length) {
    const section = el("section");
    const list = el("ul");
    for (const u of st.routing_usage) {
      const average = u.average_tokens === undefined ? "unknown" : u.average_tokens.toFixed(1);
      list.append(el("li", `${u.org}/${u.runway} · ${u.class || "unknown"} · ${pilotSetting(u.setting)} · ${average} tokens per PR · ${u.pull_requests} PRs · ${u.unknown_usage} with unknown usage`));
    }
    section.append(el("h2", "Pilot tokens per merged pull request"), list);
    root.append(section);
  }
}

function showResources(root, policy) {
  const section = el("section");
  section.append(el("h2", "Resource policy"), el("p",
    `Machine leases ${policy.machine_leased} / ${policy.machine_concurrency || "unlimited"}`));
  for (const scope of policy.scopes) {
    const card = el("article");
    const limits = scope.limits;
    card.append(el("h3", [scope.org, scope.project].filter(Boolean).join("/")),
      el("p", `${scope.leased} leased, ${scope.queued} queued. Org limit ${scope.org_concurrency || "unlimited"}` +
        (scope.project ? `, project limit ${limits.concurrency || "unlimited"}` : "") + "."));
    const details = el("dl");
    for (const window of ["daily", "weekly"]) {
      const usage = scope.usage[window];
      details.append(el("dt", window), el("dd",
        `${usage.used} / ${usage.limit || "unlimited"} tokens, resets ${usage.resets_at}` +
        (usage.projected_to_run_out ? `, projected runway ${usage.runway_seconds}s` : "")));
    }
    details.append(el("dt", "Session limits"), el("dd",
      `${limits.maxTurns || "unlimited"} turns, ${limits.maxContextTokens || "unlimited"} context tokens, ` +
      `${limits.maxWallSeconds || "unlimited"} wall seconds, ${limits.maxHandoffs || "unlimited"} handoffs in a row` +
      (limits.handoffSeconds ? `, ${limits.handoffSeconds}s for handoff` : "")));
    const levels = Object.entries(limits.checksByClass || {}).map(([name, level]) => `${name} ${level}`);
    if (levels.length) {
      details.append(el("dt", "Class checks"), el("dd", levels.join(", ")));
    }
    if (scope.hard_stop) {
      details.append(el("dt", "Dispatch held"), el("dd", scope.hard_stop.replaceAll("_", " ")));
    }
    if (scope.defer_non_urgent) {
      details.append(el("dt", "Pacing"), el("dd", "Non-urgent work is deferred" +
        (scope.paced_concurrency ? `, cap ${scope.paced_concurrency} concurrent` : "")));
    }
    card.append(details);
    section.append(card);
  }
  if (policy.decisions?.length) {
    const list = el("ul");
    for (const d of policy.decisions) {
      const actions = [d.reason.replaceAll("_", " ")];
      if (d.defer_non_urgent) actions.push("defer non-urgent");
      if (d.paced_concurrency) actions.push(`cap ${d.paced_concurrency} concurrent`);
      if (d.check_level) actions.push(`checks ${d.check_level}`);
      if (d.routing) actions.push(`Pilot ${pilotSetting(d.routing.setting)} (${d.routing.reason.replaceAll("_", " ")})`);
      list.append(el("li", `${d.org}/${d.run || d.project || "*"} — ${actions.join(", ")}`));
    }
    section.append(el("h3", "Dispatch decisions"), list);
  }
  root.append(section);
}

document.addEventListener("DOMContentLoaded", () => {
  $("pair-button").addEventListener("click", pair);
  $("forget").addEventListener("click", forget);
  for (const b of document.querySelectorAll("nav button")) {
    b.addEventListener("click", () => show(b.dataset.view));
  }
  start();
});
