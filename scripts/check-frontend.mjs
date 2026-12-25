// Frontend gate: JS syntax + behaviour tests for nav.js/timer.js and
// static accessibility checks over the templ sources. No dependencies;
// run with `node scripts/check-frontend.mjs` (make frontend-check).
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import vm from "node:vm";

let failures = 0;
function check(name, cond) {
  if (cond) {
    console.log("ok - " + name);
  } else {
    failures++;
    console.error("FAIL - " + name);
  }
}

// ---------- syntax: every first-party JS file must parse ----------
for (const file of readdirSync("web/static/js")) {
  if (!file.endsWith(".js")) continue;
  const src = readFileSync(join("web/static/js", file), "utf8");
  try {
    new vm.Script(src, { filename: file });
    check("syntax " + file, true);
  } catch (e) {
    check("syntax " + file + " (" + e.message + ")", false);
  }
}

// ---------- tiny DOM stub ----------
class El {
  constructor(tag = "div") {
    this.tagName = tag.toUpperCase();
    this.attrs = {};
    this.listeners = {};
    this.style = {};
    this.children = [];
    this.isConnected = true;
    this.id = "";
    this.textContent = "";
    const classes = new Set();
    this.classList = {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      contains: (c) => classes.has(c),
      toggle: (c, force) => (force ? classes.add(c) : classes.delete(c)),
    };
    this._classes = classes;
  }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === "id") this.id = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  hasAttribute(k) { return k in this.attrs; }
  removeAttribute(k) { delete this.attrs[k]; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  dispatch(type, evt = {}) {
    evt.target = evt.target || this;
    evt.preventDefault = evt.preventDefault || (() => { evt.defaultPrevented = true; });
    for (const fn of this.listeners[type] || []) fn(evt);
    return evt;
  }
  querySelector() { return null; }
  querySelectorAll() { return []; }
  closest() { return null; }
  contains(el) { return this.children.includes(el); }
  focus() { this.focused = true; if (this._doc) this._doc.activeElement = this; }
}

function makeDocument() {
  const doc = new El("#document");
  doc.documentElement = new El("html");
  doc.body = new El("body");
  doc.body._doc = doc;
  doc.activeElement = doc.body;
  doc.cookie = "";
  doc.querySelector = () => null;
  doc.querySelectorAll = () => [];
  doc.getElementById = () => null;
  return doc;
}

function storage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    get length() { return map.size; },
    key: (i) => [...map.keys()][i] ?? null,
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

// ---------- nav.js behaviour ----------
{
  const doc = makeDocument();
  const session = storage({
    "htmx-history-cache": "snapshot-rahasia",
    "htmx-history-cache-2": "snapshot-2",
    "lainnya": "tetap",
  });
  const banner = new El("div");
  banner.classList.add("hidden");
  const bannerText = new El("span");
  bannerText.textContent = "Umum";
  banner.querySelector = (sel) => (sel === "[data-htmx-error-text]" ? bannerText : null);
  banner.scrollIntoView = () => { banner.scrolled = true; };
  doc.getElementById = (id) => (id === "global-htmx-error" ? banner : null);
  const sandbox = {
    document: doc,
    console,
    setTimeout, clearTimeout,
    // Just enough of a parser: the text of the first <p>.
    DOMParser: class {
      parseFromString(source) {
        const m = source.match(/<p>(.*?)<\/p>/);
        return { querySelector: () => (m ? { textContent: m[1] } : null) };
      }
    },
  };
  sandbox.window = {
    sessionStorage: session,
    localStorage: storage(),
    addEventListener: () => {},
    innerWidth: 1280,
    matchMedia: () => ({ matches: false }),
    scrollTo: () => {},
  };
  vm.createContext(sandbox);
  vm.runInContext(readFileSync("web/static/js/nav.js", "utf8"), sandbox);
  check("nav.js sets inp-js (not inp-anim)",
    doc.documentElement.classList.contains("inp-js") &&
    !doc.documentElement.classList.contains("inp-anim"));
  check("nav.js purges legacy htmx history snapshots on load",
    !session._map.has("htmx-history-cache") &&
    !session._map.has("htmx-history-cache-2") &&
    session._map.get("lainnya") === "tetap");

  // Logout submit purges again.
  session.setItem("htmx-history-cache", "baru");
  const form = new El("form");
  form.setAttribute("action", "/logout");
  doc.dispatch("submit", { target: form });
  check("nav.js purges history snapshots on logout submit",
    !session._map.has("htmx-history-cache"));

  // Error partials swap; full documents / plain text do not.
  const target = new El("div");
  const fire = (detail) => doc.body.dispatch("htmx:beforeSwap", { detail });
  let d = { target, xhr: { status: 422, getResponseHeader: () => "text/html; charset=utf-8" },
            serverResponse: '<div role="alert">Gagal</div>', shouldSwap: false, isError: true };
  fire(d);
  check("error fragment partial is swapped", d.shouldSwap === true && d.isError === false);
  d = { target, xhr: { status: 500, getResponseHeader: () => "text/html" },
        serverResponse: "<!doctype html><html>…</html>", shouldSwap: false, isError: true };
  fire(d);
  check("full error document is not swapped into a fragment", d.shouldSwap === false);
  d = { target, xhr: { status: 500, getResponseHeader: () => "text/plain" },
        serverResponse: "boom", shouldSwap: false, isError: true };
  fire(d);
  check("plain-text error is not swapped", d.shouldSwap === false);
  d = { target, xhr: { status: 200, getResponseHeader: () => "text/html" },
        serverResponse: "<div>ok</div>", shouldSwap: true, isError: false };
  fire(d);
  check("success response untouched", d.shouldSwap === true && d.isError === false);

  // A full error page is not swapped in, but its message must reach the user
  // instead of the generic connection text.
  const errorText = banner.querySelector("[data-htmx-error-text]");
  const failWith = (event, xhr) => doc.body.dispatch(event, { detail: { target, xhr } });
  const html = (responseText) => ({ status: 422, responseText, getResponseHeader: () => "text/html; charset=utf-8" });
  failWith("htmx:responseError", html("<!doctype html><p>kata sandi tidak sesuai</p>"));
  check("server error message shown in the banner",
    errorText.textContent === "kata sandi tidak sesuai" && !banner.classList.contains("hidden"));
  check("banner scrolled into view", banner.scrolled === true);
  failWith("htmx:responseError", html("<!doctype html>"));
  check("error page without a message falls back to the generic text", errorText.textContent === "Umum");
  failWith("htmx:responseError", html("<!doctype html><p>lama</p>"));
  failWith("htmx:sendError", undefined);
  check("connection failure shows the generic text again", errorText.textContent === "Umum");
  failWith("htmx:responseError", { status: 500, responseText: "<p>boom</p>", getResponseHeader: () => "text/plain" });
  check("plain-text error keeps the generic text", errorText.textContent === "Umum");

  // aria-busy lifecycle.
  doc.body.dispatch("htmx:beforeRequest", { detail: { target } });
  check("aria-busy set during request", target.getAttribute("aria-busy") === "true");
  doc.body.dispatch("htmx:afterRequest", { detail: { target } });
  check("aria-busy cleared after request", target.getAttribute("aria-busy") === null);

  // Focus restoration: focus was inside the swapped region and the
  // swap removed it -> focus lands on the alert.
  const region = new El("div"); region._doc = doc;
  const oldBtn = new El("button"); oldBtn._doc = doc;
  region.children = [oldBtn];
  doc.activeElement = oldBtn;
  doc.body.dispatch("htmx:beforeSwap", { detail: { target: region, xhr: { status: 200, getResponseHeader: () => "text/html" }, serverResponse: "<div/>" } });
  const alert = new El("div"); alert._doc = doc;
  region.querySelector = (sel) => (sel === '[role="alert"]' ? alert : null);
  doc.activeElement = doc.body; // swap dropped focus to body
  doc.body.dispatch("htmx:afterSwap", { detail: { target: region, swapSpec: { swapStyle: "innerHTML" } } });
  check("focus restored to alert after swap", alert.focused === true);
}

// ---------- timer.js autosave behaviour ----------
{
  const doc = makeDocument();
  const form = new El("form");
  form.setAttribute("data-autosave-url", "/autosave");
  form.answers = "v1";
  const status = new El("span");
  form.querySelector = (sel) => (sel === "[data-autosave-status]" ? status : null);
  doc.querySelector = (sel) => (sel === "[data-attempt-form]" ? form : null);
  doc.querySelectorAll = () => [];

  const timers = [];
  const beacons = [];
  const fetches = [];
  class FakeFormData { constructor(f) { this.answers = f.answers; } }
  const sandbox = {
    document: doc,
    console,
    FormData: FakeFormData,
    AbortController,
    fetch: (url, opts) => new Promise((resolve) => fetches.push({ url, opts, resolve })),
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimeout: () => {},
    setInterval: () => 0,
    clearInterval: () => {},
    navigator: { sendBeacon: (url, data) => { beacons.push({ url, data }); return true; } },
  };
  const windowListeners = {};
  sandbox.window = {
    addEventListener: (t, fn) => { (windowListeners[t] ||= []).push(fn); },
  };
  sandbox.navigator = sandbox.navigator;
  vm.createContext(sandbox);
  vm.runInContext(readFileSync("web/static/js/timer.js", "utf8"), sandbox);

  const runTimers = () => { const t = timers.splice(0); for (const x of t) x.fn(); };
  const tick = () => new Promise((r) => setImmediate(r));

  form.dispatch("change");
  runTimers(); // debounce -> autosave v1
  check("autosave fires after change", fetches.length === 1 && fetches[0].opts.body.answers === "v1");

  // Answer changes while v1 is in flight: no parallel request.
  form.answers = "v2";
  form.dispatch("change");
  runTimers();
  check("no parallel autosave while one is in flight", fetches.length === 1);

  // v1 acknowledged -> v2 is sent immediately.
  fetches[0].resolve({ ok: true });
  await tick(); await tick();
  check("newer answers saved right after in-flight completes",
    fetches.length === 2 && fetches[1].opts.body.answers === "v2");
  fetches[1].resolve({ ok: true });
  await tick(); await tick();

  // Dirty again, then pagehide: beacon flush carries the newest set.
  form.answers = "v3";
  form.dispatch("change");
  for (const fn of windowListeners["pagehide"] || []) fn();
  check("pagehide beacon flushes newest answers",
    beacons.length === 1 && beacons[0].data.answers === "v3");
}

// ---------- timer.js counts down on the server clock ----------
for (const [label, skewMs, leftMs, text, submits] of [
  ["fast device clock does not submit early", 10 * 60000, 5 * 60000, "05:00", 0],
  ["slow device clock does not hide expiry", -10 * 60000, -1000, "Waktu habis", 1],
]) {
  const doc = makeDocument();
  const form = new El("form");
  let submitted = 0;
  form.requestSubmit = () => { submitted++; };
  const badge = new El("span");
  const device = Date.UTC(2026, 0, 1, 3, 0, 0);
  const server = device - skewMs;
  badge.setAttribute("data-server-now", new Date(server).toISOString());
  badge.setAttribute("data-expires-at", new Date(server + leftMs).toISOString());
  doc.querySelector = (sel) => (sel === "[data-attempt-form]" ? form : null);
  doc.querySelectorAll = (sel) => (sel === "[data-expires-at]" ? [badge] : []);
  const sandbox = {
    document: doc, console,
    Date: { now: () => device, parse: Date.parse },
    setTimeout: () => 0, clearTimeout: () => {}, setInterval: () => 0,
    window: { addEventListener: () => {} },
  };
  vm.createContext(sandbox);
  vm.runInContext(readFileSync("web/static/js/timer.js", "utf8"), sandbox);
  check("timer: " + label, badge.textContent === text && submitted === submits);
}

// ---------- static a11y checks over templ sources ----------
function* walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) yield* walk(p);
    else if (name.endsWith(".templ")) yield p;
  }
}
let thBad = [], imgBad = [], pressedBad = [], langOK = false, skipOK = false;
for (const file of walk("internal")) {
  const src = readFileSync(file, "utf8");
  for (const m of src.matchAll(/<th(?=[\s>])[^>]*>/g)) {
    if (!/\bscope=/.test(m[0])) thBad.push(file + ": " + m[0].slice(0, 60));
  }
  for (const m of src.matchAll(/<img(?=[\s>])[^>]*>/g)) {
    if (!/\balt=/.test(m[0])) imgBad.push(file + ": " + m[0].slice(0, 60));
  }
  for (const m of src.matchAll(/<a(?=[\s>])[^>]*aria-pressed[^>]*>/g)) {
    pressedBad.push(file + ": " + m[0].slice(0, 60));
  }
  if (/<html[^>]*\blang=/.test(src)) langOK = true;
  if (/href="#main-content"/.test(src)) skipOK = true;
}
check("every <th> has scope" + (thBad.length ? " (" + thBad[0] + ")" : ""), thBad.length === 0);
check("every <img> has alt" + (imgBad.length ? " (" + imgBad[0] + ")" : ""), imgBad.length === 0);
check("no aria-pressed on links", pressedBad.length === 0);
check("html lang present", langOK);
check("skip link present", skipOK);

// CSS gates: reveal hiding must key on inp-anim, never inp-js; radio /
// checkbox labels keep a 44px target.
const css = readFileSync("web/styles/input.css", "utf8");
check("reveal hiding gated on inp-anim only",
  css.includes("html.inp-anim") && !/html\.inp-js[^{]*data-reveal/.test(css));
check("44px label targets in CSS", /min-height:\s*2\.75rem/.test(css));

if (failures > 0) {
  console.error(failures + " frontend check(s) failed");
  process.exit(1);
}
console.log("frontend checks passed");
