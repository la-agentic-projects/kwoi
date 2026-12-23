// kwoi fleet UI: read-only views over /api (see internal/ui). No framework, no build step.
"use strict";

const REFRESH_MS = 2000;
const PAGE = 50;
const state = { q: "", status: "", offset: 0, route: null, timer: null, lastOk: 0 };

const $ = (id) => document.getElementById(id);
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const fmt = (n) => Number(n || 0).toLocaleString("en-US");
const plural = (n, word) => `${fmt(n)} ${word}${n === 1 ? "" : "s"}`;
// Go encodes a zero metav1.Duration as "0s".
const durSet = (d) => d && !/^0s?$/.test(d);

function age(t) {
  if (!t || t.startsWith("0001")) return "–";
  let s = Math.max(0, Math.round((Date.now() - new Date(t).getTime()) / 1000));
  return dur(s);
}
function dur(s) {
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  if (d) return `${d}d ${h}h`;
  if (h) return `${h}h ${m}m`;
  if (m) return `${m}m ${s % 60}s`;
  return `${s}s`;
}
function bytes(b) {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (b >= 1024 && i < units.length - 1) { b /= 1024; i++; }
  return `${b.toFixed(i ? 1 : 0)} ${units[i]}`;
}
function labels(l) {
  return Object.entries(l || {}).sort().map(([k, v]) => `${k}=${v}`).join(" · ");
}
function ratio(a, b, warnClass = "warn") {
  if (!b) return "–";
  const text = `${fmt(a)}/${fmt(b)}`;
  return a < b ? `<span class="${warnClass}">${text}</span>` : text;
}
function badge(status, text) {
  return `<span class="badge b-${esc(status)}">${esc(text)}</span>`;
}

async function api(path) {
  const r = await fetch(path, { cache: "no-store" });
  if (!r.ok) throw new Error(`${r.status} ${await r.text()}`);
  return r.json();
}

function setLive(ok) {
  if (ok) state.lastOk = Date.now();
  const stale = Date.now() - state.lastOk > REFRESH_MS * 3;
  $("live").classList.toggle("stale", stale);
  $("live-text").textContent = stale ? "disconnected" : `live · ${REFRESH_MS / 1000} s`;
}

function header(s) {
  $("api").textContent = s.apiServer || "";
  $("version").textContent = s.version || "";
  $("uptime").textContent = `up ${dur(s.uptimeSeconds)}`;
}

// ---------- fleet view ----------

function fleetSkeleton() {
  $("crumb").textContent = "fleet";
  document.title = "kwoi fleet";
  $("view").innerHTML = `
  <div class="head"><h1>Fleet overview</h1><span class="muted" id="generated"></span></div>
  <section class="row" id="tiles"></section>
  <section class="row">
    <div class="card pad main-col">
      <div class="head"><h2>Fleet map</h2><span class="muted" id="map-note" style="font-size:12px"></span></div>
      <div class="map" id="map" role="img" aria-label="Fleet map"></div>
      <div class="legend">
        <span><i class="s-healthy"></i>healthy</span><span><i class="s-degraded"></i>degraded</span>
        <span><i class="s-faults"></i>fault injection</span><span><i class="s-scenario"></i>scenario</span>
        <span><i class="s-outage"></i>outage</span>
      </div>
    </div>
    <div class="side-col">
      <div class="card pad"><h2>Active scenarios</h2><div id="scenarios" style="display:flex;flex-direction:column;gap:8px"></div></div>
      <div class="card pad" id="process"><h2>Simulator</h2></div>
    </div>
  </section>
  <section class="card">
    <div class="toolbar">
      <h2 style="margin-right:8px">Clusters</h2>
      <label class="search">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><circle cx="11" cy="11" r="7"></circle><path d="M20 20l-4-4"></path></svg>
        <input id="q" aria-label="Search clusters" placeholder="Search name or label=value" autocomplete="off">
      </label>
      <div class="chips" id="chips"></div>
    </div>
    <div class="scroll"><table class="t">
      <thead><tr><th scope="col">Name</th><th scope="col">Labels</th><th scope="col">Nodes</th><th scope="col">Deployments</th><th scope="col">Pods</th><th scope="col">Status</th><th scope="col">Age</th></tr></thead>
      <tbody id="rows"></tbody>
    </table></div>
    <div class="foot"><span id="range"></span>
      <div style="display:flex;gap:6px">
        <button class="icon-btn" id="prev" aria-label="Previous page">‹</button>
        <button class="icon-btn" id="next" aria-label="Next page">›</button>
      </div>
    </div>
  </section>`;
  const q = $("q");
  q.value = state.q;
  let debounce;
  q.addEventListener("input", () => {
    clearTimeout(debounce);
    debounce = setTimeout(() => { state.q = q.value.trim(); state.offset = 0; refresh(); }, 200);
  });
  $("prev").addEventListener("click", () => { state.offset = Math.max(0, state.offset - PAGE); refresh(); });
  $("next").addEventListener("click", () => { state.offset += PAGE; refresh(); });
}

function renderSummary(s) {
  header(s);
  const c = s.clusters, n = s.counts;
  $("generated").textContent = `updated ${new Date(s.generatedAt).toLocaleTimeString()}`;
  const notReady = n.nodes - n.nodesReady, notAvail = n.deployments - n.deploymentsAvailable;
  const pct = (x) => (n.pods ? (100 * x) / n.pods : 0);
  $("tiles").innerHTML = `
    <div class="card tile"><span class="label">Clusters</span><span class="value num">${fmt(c.total)}</span>
      <span class="sub"><span style="color:var(--accent)">${fmt(c.total - c.outage)}</span> available${c.outage ? ` · <span class="warn">${fmt(c.outage)}</span> outage` : ""}</span></div>
    <div class="card tile"><span class="label">Nodes</span><span class="value num">${fmt(n.nodes)}</span>
      <span class="sub"><span style="color:var(--accent)">${fmt(n.nodesReady)}</span> ready${notReady ? ` · <span class="warn">${fmt(notReady)}</span> not ready` : ""}</span></div>
    <div class="card tile"><span class="label">Deployments</span><span class="value num">${fmt(n.deployments)}</span>
      <span class="sub"><span style="color:var(--accent)">${fmt(n.deploymentsAvailable)}</span> available${notAvail ? ` · <span class="bad">${fmt(notAvail)}</span> progressing` : ""}</span></div>
    <div class="card tile"><span class="label">Pods</span><span class="value num">${fmt(n.pods)}</span>
      <div class="bar" aria-hidden="true"><span style="width:${pct(n.podsRunning)}%;background:var(--accent)"></span><span style="width:${pct(n.podsPending)}%;background:var(--faults)"></span><span style="width:${pct(n.podsFailed)}%;background:var(--scenario)"></span></div>
      <span class="sub">${fmt(n.podsRunning)} running · ${fmt(n.podsPending)} pending · ${fmt(n.podsFailed)} failed</span></div>`;

  const m = s.map;
  $("map-note").textContent = m.clustersPerCell > 1 ? `each square ≈ ${fmt(m.clustersPerCell)} clusters · colour: worst state · strength: share affected` : "each square = 1 cluster";
  $("map").innerHTML = m.cells.length ? m.cells.map((st, i) => st === "healthy" || m.clustersPerCell === 1 ? `<span class="s-${esc(st)}"></span>`
    : `<span style="background:color-mix(in srgb, var(--${esc(st)}) ${Math.round(20 + 0.8 * (m.share[i] || 0))}%, var(--healthy))"></span>`).join("") : "";
  $("map").setAttribute("aria-label", `Fleet map: ${fmt(c.healthy)} healthy, ${fmt(c.degraded)} degraded, ${fmt(c.faults)} with fault injection, ${fmt(c.scenario)} in scenarios, ${fmt(c.outage)} outage`);

  const sc = s.scenarios || [];
  $("scenarios").innerHTML = (sc.length ? sc.map((x) => `
    <div class="scen"><div class="kv"><span class="mono">${esc(x.type)}</span><span style="color:var(--soft)">${x.endsAt ? `${dur(Math.max(0, Math.round((new Date(x.endsAt) - Date.now()) / 1000)))} left` : "until stopped"}</span></div>
    <span class="muted" style="font-size:12px">${plural(x.count, "cluster")}${x.selector ? ` · ${esc(x.selector)}` : ""} · ${esc(x.id)}</span></div>`).join("")
    : `<span class="muted" style="font-size:13px">None</span>`) +
    (c.faults ? `<span class="muted" style="font-size:12px">${plural(c.faults, "cluster")} with manual fault profiles</span>` : "");

  const p = s.process;
  $("process").innerHTML = `<h2>Simulator</h2>
    <div class="kv"><span>Heap in use</span><span class="num">${bytes(p.heapInuseBytes)}</span></div>
    <div class="kv"><span>Objects</span><span class="num">${fmt(n.objects)}</span></div>
    <div class="kv"><span>Open watches</span><span class="num">${fmt(p.watches)}</span></div>
    <div class="kv"><span>Simulation queue</span><span class="num">${fmt(p.queue)}</span></div>`;
}

function renderList(l) {
  const f = l.filter;
  const chips = [["", "All", f.total], ["outage", "Outage", f.outage], ["faults", "Faults", f.faults + f.scenario], ["degraded", "Degraded", f.degraded]];
  $("chips").innerHTML = chips.map(([v, label, cnt]) =>
    `<button class="chip" data-status="${v}" aria-pressed="${state.status === v}">${label} ${fmt(cnt)}</button>`).join("");
  $("chips").querySelectorAll("button").forEach((b) => b.addEventListener("click", () => {
    state.status = b.dataset.status; state.offset = 0; refresh();
  }));
  $("rows").innerHTML = l.items.length ? l.items.map((r) => {
    const n = r.counts, href = `#/cluster/${encodeURIComponent(r.name)}`;
    return `<tr><th scope="row"><a class="mono" href="${href}">${esc(r.name)}</a></th>
      <td class="labels" title="${esc(labels(r.labels))}">${esc(labels(r.labels)) || "–"}</td>
      <td>${ratio(n.nodesReady, n.nodes)}</td><td>${ratio(n.deploymentsAvailable, n.deployments)}</td>
      <td>${n.podsFailing ? `<span class="bad">${fmt(n.podsRunning)}/${fmt(n.pods)}</span>` : ratio(n.podsRunning, n.pods)}</td>
      <td>${badge(r.status, r.statusText)}</td><td class="muted">${age(r.createdAt)}</td></tr>`;
  }).join("") : `<tr><td colspan="7"><div class="empty">${state.q || state.status ? "No cluster matches." : "No clusters yet. Create some with <span class=\"mono\">kwoi create clusters --replicas 100</span>."}</div></td></tr>`;
  const from = l.total ? l.offset + 1 : 0, to = Math.min(l.offset + l.items.length, l.total);
  $("range").textContent = `Sorted by status · ${fmt(from)}–${fmt(to)} of ${fmt(l.total)}`;
  $("prev").disabled = l.offset === 0;
  $("next").disabled = to >= l.total;
}

// ---------- cluster view ----------

function clusterSkeleton(name) {
  $("crumb").innerHTML = `<a href="#/" class="muted">fleet</a> <span class="sep">/</span> <span class="mono" style="color:var(--text)">${esc(name)}</span>`;
  document.title = `${name} · kwoi`;
  $("view").innerHTML = `<div id="detail"><div class="empty">Loading ${esc(name)} …</div></div>`;
}

function renderCluster(d) {
  const n = d.counts, cmd = `kwoi kubeconfig ${d.name}`;
  const faults = [];
  if (d.faults) {
    if (durSet(d.faults.latency)) faults.push(["Latency", d.faults.latency + (durSet(d.faults.jitter) ? ` ± ${d.faults.jitter}` : "")]);
    if (d.faults.errorRate) faults.push(["Error rate", `${Math.round(d.faults.errorRate * 100)} % · HTTP ${d.faults.errorCode || 503}`]);
    if (d.faults.timeoutRate) faults.push(["Timeouts", `${Math.round(d.faults.timeoutRate * 100)} %`]);
    if (durSet(d.faults.watchDisconnectAfter)) faults.push(["Watch disconnect", d.faults.watchDisconnectAfter]);
  }
  if (d.workload) {
    if (d.workload.notReadyNodes) faults.push(["Unreachable nodes", d.workload.notReadyNodes]);
    if ((d.workload.failingImages || []).length) faults.push(["Failing images", d.workload.failingImages.join(", ")]);
    if (d.workload.imagePullFailureRate) faults.push(["Image pull failures", `${Math.round(d.workload.imagePullFailureRate * 100)} %`]);
    if (d.workload.podFailureRate) faults.push(["Pod failures", `${Math.round(d.workload.podFailureRate * 100)} %`]);
  }
  const pct = (x) => (n.pods ? (100 * x) / n.pods : 0);
  $("detail").innerHTML = `
  <div class="head" style="margin-bottom:20px">
    <div style="display:flex;flex-direction:column;gap:8px">
      <div style="display:flex;flex-wrap:wrap;align-items:center;gap:12px"><h1 class="title-mono">${esc(d.name)}</h1>${badge(d.status, d.statusText)}</div>
      <span class="muted" style="font-size:13px">${esc(labels(d.labels)) || "no labels"} · ${d.kubernetesVersion ? `Kubernetes ${esc(d.kubernetesVersion)} · ` : ""}created ${age(d.createdAt)} ago · uid ${esc(d.uid)}</span>
    </div>
    <button class="btn" id="copy" title="Copies the command; the UI never shows credentials">
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><rect x="9" y="9" width="11" height="11" rx="2"></rect><path d="M5 15V5a1 1 0 0 1 1-1h10"></path></svg>
      <span id="copy-text" class="mono">${esc(cmd)}</span></button>
  </div>
  <section class="row" style="margin-bottom:20px">
    <div class="card tile"><span class="label">Nodes</span><span class="value num">${fmt(n.nodes)} <small>/ ${fmt(n.nodesReady)} ready</small></span></div>
    <div class="card tile"><span class="label">Deployments</span><span class="value num">${fmt(n.deployments)} <small>/ ${fmt(n.deploymentsAvailable)} available</small></span></div>
    <div class="card tile"><span class="label">Pods</span><span class="value num">${fmt(n.pods)} <small>${fmt(n.podsRunning)} running</small></span></div>
    <div class="card tile"><span class="label">Objects</span><span class="value num">${fmt(n.objects)} <small>in ${plural(n.namespaces, "namespace")}</small></span></div>
  </section>
  ${d.available ? "" : `<div class="error" style="margin-bottom:20px">Simulated outage: the cluster's API answers 503. The UI reads the store directly and still shows its state.</div>`}
  <section class="row">
    <div class="main-col" style="display:flex;flex-direction:column;gap:16px">
      <div class="card"><h2 style="padding:16px 20px 6px">Deployments</h2>${table(["Name", "Namespace", "Ready", "Image", "Age"], d.deployments.map((x) => [
        esc(x.name), `<span class="muted">${esc(x.namespace)}</span>`, ratio(x.ready, x.replicas), `<span class="muted">${esc(x.image)}</span>`, `<span class="muted">${age(x.createdAt)}</span>`]), "No deployments")}</div>
      <div class="card"><h2 style="padding:16px 20px 6px">Nodes</h2>${table(["Name", "Status", "Pods", "CPU / memory", "Age"], d.nodes.map((x) => [
        esc(x.name), x.ready ? badge("healthy", "Ready") : badge("degraded", "NotReady"), fmt(x.pods), `<span class="muted">${esc(x.cpu || "–")} cores · ${esc(x.memory || "–")}</span>`, `<span class="muted">${age(x.createdAt)}</span>`]), "No nodes")}</div>
      ${d.truncated ? `<span class="muted" style="font-size:12px">Lists show the first 200 entries.</span>` : ""}
    </div>
    <div class="side-col">
      <div class="card pad"><h2>Pods by phase</h2>
        <div class="bar" style="height:8px" aria-hidden="true"><span style="width:${pct(n.podsRunning)}%;background:var(--accent)"></span><span style="width:${pct(n.podsPending)}%;background:var(--faults)"></span><span style="width:${pct(n.podsFailed)}%;background:var(--scenario)"></span></div>
        <div class="kv"><span>Running</span><span class="num">${fmt(n.podsRunning)}</span></div>
        <div class="kv"><span>Pending</span><span class="num">${fmt(n.podsPending)}</span></div>
        <div class="kv"><span>Succeeded</span><span class="num">${fmt(n.podsSucceeded)}</span></div>
        <div class="kv"><span>Failed</span><span class="num">${fmt(n.podsFailed)}</span></div>
        ${n.podsFailing ? `<div class="kv"><span>Failing (incl. image pull)</span><span class="num bad">${fmt(n.podsFailing)}</span></div>` : ""}
      </div>
      <div class="card pad"><h2>Fault profile</h2>${faults.length ? faults.map(([k, v]) => `<div class="kv"><span>${esc(k)}</span><span>${esc(v)}</span></div>`).join("") : `<span class="muted" style="font-size:13px">None</span>`}</div>
      <div class="card pad"><h2>Recent events</h2><div class="events">${d.events.length ? d.events.map((e) =>
        `<div><span>${esc(e.message || e.reason)}</span><small>${esc(e.object)} · ${age(e.time)}</small></div>`).join("") : `<span class="muted">None. kwoi does not emit Events itself; Events written by clients appear here.</span>`}</div></div>
    </div>
  </section>`;
  $("copy").addEventListener("click", async () => {
    try { await navigator.clipboard.writeText(cmd); $("copy-text").textContent = "copied"; } catch { $("copy-text").textContent = cmd; }
    setTimeout(() => { const t = $("copy-text"); if (t) t.textContent = cmd; }, 1500);
  });
}

function table(cols, rows, empty) {
  if (!rows.length) return `<div class="empty">${esc(empty)}</div>`;
  return `<div class="scroll"><table class="t"><thead><tr>${cols.map((c) => `<th scope="col">${esc(c)}</th>`).join("")}</tr></thead><tbody>${
    rows.map((r) => `<tr><th scope="row" class="mono">${r[0]}</th>${r.slice(1).map((c) => `<td>${c}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`;
}

// ---------- routing and refresh ----------

function route() {
  const m = location.hash.match(/^#\/cluster\/(.+)$/);
  return m ? { view: "cluster", name: decodeURIComponent(m[1]) } : { view: "fleet" };
}

async function refresh() {
  clearTimeout(state.timer);
  const r = state.route;
  try {
    if (r.view === "fleet") {
      const params = new URLSearchParams({ q: state.q, status: state.status, offset: state.offset, limit: PAGE });
      const [s, l] = await Promise.all([api("/api/summary"), api(`/api/clusters?${params}`)]);
      if (state.route !== r) return;
      renderSummary(s);
      renderList(l);
    } else {
      const [s, d] = await Promise.all([api("/api/summary"), api(`/api/clusters/${encodeURIComponent(r.name)}`)]);
      if (state.route !== r) return;
      header(s);
      renderCluster(d);
    }
    setLive(true);
  } catch (e) {
    setLive(false);
    if (r.view === "cluster" && String(e.message).startsWith("404")) {
      $("detail").innerHTML = `<div class="error">Cluster ${esc(r.name)} does not exist (any more). <a href="#/">Back to the fleet</a></div>`;
      return;
    }
  }
  if (!document.hidden) state.timer = setTimeout(refresh, REFRESH_MS);
}

function navigate() {
  state.route = route();
  if (state.route.view === "fleet") fleetSkeleton(); else clusterSkeleton(state.route.name);
  refresh();
}

window.addEventListener("hashchange", navigate);
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
navigate();
