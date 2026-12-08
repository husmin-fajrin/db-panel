// Browser tour of the panel under its Content-Security-Policy (spec 5.8,
// 5.13), run by TestE2EBrowserCSPTour (internal/panel/e2e_browser_csp_test.go,
// build tag e2e_browser), which starts a panel with a master and two
// replicas and passes:
//   BASE      the panel's https URL
//   PASSWORD  admin's password
// The test drives the tour in rounds, one JSON command per line on the
// standard input, because it changes the servers' state between rounds:
//   {"tour": [{"path": "/x", "pattern": "GET /x", "expect": 200}, ...]}
//       visits each path in the same browser (public pages before the
//       login command, the rest after it) and on each HTML page opens
//       every dialog it can (below);
//   {"login": true}  logs in as admin;
//   {"end": true}    closes the browser.
// It answers each command with one line "SELESAI <json>": the pages
// visited (status, final URL, the CSP header served), the keys of the
// dialogs opened in this round, the dialogs or confirmation buttons it
// saw and could not open (with why), and the problems found. A problem is
// a securitypolicyviolation event (caught by a listener installed before
// any page script runs), a console error, a script error on the page, a
// failed or blocked request, an answer of 400 or more that the command did
// not expect, a page served without the CSP header, a form posted by the
// tour (it never confirms anything), or a dialog that did not open.
//
// Dialogs. On each page it opens, once per tour:
//   - every <dialog>, keyed by its id or, for an unnamed one, by the
//     x-data component around it ("x-data:confirmSnooze"): through a
//     button data-open-modal="<id>", a button with an Alpine @click in the
//     same component (checking one database first for "Lepas database"),
//     or, for a dialog the page opens itself (x-data="openDialog"), the
//     form posting to ".../prepare" that reloads the page with it open;
//   - the password confirmation dialog (#modal-konfirmasi) of every
//     button with data-confirm-action, keyed by the action's name before
//     any ":" and where the button is ("unlock_master@modal-repair",
//     "repair_token@page"), after making its form valid and, for
//     data-confirm-when-changed, changing a field it names.
// Each confirmation dialog must show its text, and is left with Batal,
// which must reopen the dialog it came from; other dialogs are left with
// Escape. Nothing is confirmed: a form the tour submits is a problem.
// Needs Node with the playwright package and its Chromium.
"use strict";
const { chromium } = require("playwright");
const readline = require("readline");

function need(name) {
  const v = process.env[name];
  if (!v) {
    throw new Error(name + " is not set");
  }
  return v;
}

async function main() {
  const base = need("BASE");
  const password = need("PASSWORD");

  const browser = await chromium.launch();
  try {
    // The panel's certificate comes from its own CA, which this browser
    // does not have installed.
    const context = await browser.newContext({ ignoreHTTPSErrors: true });
    // Per round: what the tour found.
    let round = null;
    // current is the entry being toured (for the expected status).
    let current = null;
    const opened = new Set(); // every dialog key opened so far, all rounds
    const problem = (s) => round.problems.push(s);

    // securitypolicyviolation, reported before any page script runs.
    await context.exposeBinding("__cspTour", (src, v) => {
      problem(`CSP violation on ${v.page}: directive ${v.directive}, blocked ${v.blocked || "(inline)"}, ` +
        `source ${v.source || "-"}:${v.line || 0}, sample ${JSON.stringify(v.sample || "")}`);
    });
    await context.addInitScript(() => {
      document.addEventListener(
        "securitypolicyviolation",
        (e) => {
          window.__cspTour({
            page: location.href,
            directive: e.violatedDirective,
            blocked: e.blockedURI,
            source: e.sourceFile,
            line: e.lineNumber,
            sample: e.sample,
          });
        },
        true,
      );
    });

    const page = await context.newPage();
    page.on("pageerror", (e) => problem(`script error on ${page.url()}: ${e.message}`));
    page.on("console", (m) => {
      if (m.type() !== "error") {
        return;
      }
      const at = (m.location() || {}).url || "";
      // The one answer the round expects to be an error status (an error
      // page) logs its own load failure.
      if (current && current.expect >= 400 && at === base + current.path &&
        m.text().startsWith("Failed to load resource")) {
        return;
      }
      problem(`console error: ${m.text()} (${at})`);
    });
    page.on("requestfailed", (r) => {
      const why = (r.failure() || {}).errorText || "";
      // Requests a navigation cuts off (the event stream, a poll) end
      // net::ERR_ABORTED; so does a post the tour blocks (reported there).
      if (why === "net::ERR_ABORTED") {
        return;
      }
      problem(`request failed: ${r.method()} ${r.url()}: ${why}`);
    });
    page.on("response", (r) => {
      if (r.status() < 400) {
        return;
      }
      if (current && current.expect === r.status() && r.url() === base + current.path) {
        return;
      }
      problem(`answer ${r.status()}: ${r.request().method()} ${r.url()}`);
    });
    // Nothing the tour does may post a form, except the ".../prepare"
    // forms that open a dialog (they read the servers, change nothing)
    // and the login.
    await page.route("**/*", (route) => {
      const r = route.request();
      if (r.method() === "POST" && r.isNavigationRequest()) {
        const path = new URL(r.url()).pathname;
        if (!path.endsWith("/prepare") && path !== "/login") {
          problem(`the tour posted a form: POST ${path}`);
          return route.abort();
        }
      }
      return route.continue();
    });

    // settle waits for the page's scripts (Alpine starts after load).
    async function settle() {
      await page.waitForLoadState("load");
      await page.waitForTimeout(150);
    }

    // visit opens entry.path and checks its answer and its CSP header.
    async function visit(entry) {
      current = entry;
      const resp = await page.goto(base + entry.path, { waitUntil: "load" });
      const status = resp ? resp.status() : 0;
      const want = entry.expect || 200;
      if (status !== want) {
        problem(`GET ${entry.path} answered ${status}, want ${want}`);
      }
      const csp = resp ? (await resp.allHeaders())["content-security-policy"] || "" : "";
      if (!csp) {
        problem(`GET ${entry.path} served no Content-Security-Policy header`);
      }
      const type = resp ? (await resp.allHeaders())["content-type"] || "" : "";
      round.visited.push({ path: entry.path, pattern: entry.pattern, status, url: page.url(), csp, type });
      await settle();
      return type.startsWith("text/html");
    }

    // tag marks el with a fresh data-tour attribute and returns its
    // locator.
    let tags = 0;
    async function locate(handle) {
      const tag = "t" + ++tags;
      await handle.evaluate((el, t) => el.setAttribute("data-tour", t), tag);
      return page.locator(`[data-tour="${tag}"]`);
    }

    const konfirmasi = page.locator("#modal-konfirmasi");
    const isOpen = (loc) => loc.evaluate((d) => d.open);

    // openConfirm opens the confirmation dialog of the button btn (a
    // locator) found in source (a dialog key, or "page") and leaves it
    // with Batal.
    async function openConfirm(btn, source) {
      const action = ((await btn.getAttribute("data-confirm-action")) || "").split(":")[0];
      const key = `${action}@${source}`;
      if (opened.has(key)) {
        return;
      }
      if (await btn.isDisabled()) {
        round.notOpened.push({ key, why: "button disabled", page: page.url() });
        return;
      }
      // data-confirm-when-changed: change the first field it names.
      const whenChanged = await btn.getAttribute("data-confirm-when-changed");
      if (whenChanged !== null) {
        const changed = await btn.evaluate((b, names) => {
          const name = names.split(" ").filter((n) => n !== "")[0];
          const el = Array.from(b.form.elements).find((x) => x.name === name);
          if (!el) {
            return false;
          }
          if (el.type === "checkbox" || el.type === "radio") {
            el.checked = !el.defaultChecked;
          } else if (el.tagName === "SELECT") {
            const other = Array.from(el.options).find((o) => !o.defaultSelected);
            if (!other) {
              return false;
            }
            other.selected = true;
          } else {
            el.value = (el.defaultValue || "") + "x";
          }
          el.dispatchEvent(new Event("input", { bubbles: true }));
          el.dispatchEvent(new Event("change", { bubbles: true }));
          return true;
        }, whenChanged);
        if (!changed) {
          round.notOpened.push({ key, why: "no field to change for data-confirm-when-changed", page: page.url() });
          return;
        }
      }
      // Make the form valid: the dialog opens only for a valid form. A
      // file field gets a small file, the rest a plain value.
      const files = await btn.evaluate((b) => {
        const out = [];
        for (const el of Array.from(b.form.elements)) {
          if (!el.willValidate || el.validity.valid) {
            continue;
          }
          if (el.type === "file") {
            const t = "f" + Math.random().toString(36).slice(2);
            el.setAttribute("data-tour-file", t);
            out.push(t);
          } else if (el.type === "checkbox" || el.type === "radio") {
            el.checked = true;
          } else if (el.tagName === "SELECT") {
            const o = Array.from(el.options).find((x) => x.value !== "");
            if (o) {
              o.selected = true;
            }
          } else if (el.type === "number") {
            el.value = el.min || "1";
          } else if (el.type === "url") {
            el.value = "https://contoh.invalid";
          } else if (el.type === "email") {
            el.value = "a@contoh.invalid";
          } else {
            el.value = "x";
          }
          el.dispatchEvent(new Event("input", { bubbles: true }));
          el.dispatchEvent(new Event("change", { bubbles: true }));
        }
        return out;
      });
      for (const t of files) {
        await page.locator(`[data-tour-file="${t}"]`).setInputFiles({
          name: "contoh.pem",
          mimeType: "application/x-pem-file",
          buffer: Buffer.from("contoh\n"),
        });
      }
      if (!(await btn.evaluate((b) => b.form.checkValidity()))) {
        round.notOpened.push({ key, why: "form stays invalid", page: page.url() });
        problem(`the form of ${key} on ${page.url()} could not be made valid`);
        return;
      }
      await btn.click();
      try {
        await konfirmasi.waitFor({ state: "visible", timeout: 3000 });
      } catch (e) {
        problem(`the confirmation dialog of ${key} did not open on ${page.url()}`);
        return;
      }
      const text = ((await konfirmasi.locator("p").first().textContent()) || "").trim();
      if (text === "") {
        problem(`the confirmation dialog of ${key} on ${page.url()} shows no text`);
      }
      opened.add(key);
      round.opened.push({ key, page: page.url(), text });
      if (!opened.has("modal-konfirmasi")) {
        opened.add("modal-konfirmasi");
        round.opened.push({ key: "modal-konfirmasi", page: page.url() });
      }
      await konfirmasi.getByRole("button", { name: "Batal", exact: true }).click();
      await konfirmasi.waitFor({ state: "hidden" });
      if (source !== "page") {
        const src = page.locator(`dialog[data-tour-dialog="${source}"]`);
        try {
          await page.waitForFunction((d) => d.open, await src.elementHandle(), { timeout: 2000 });
        } catch (e) {
          problem(`Batal of ${key} on ${page.url()} did not reopen ${source}`);
        }
      }
    }

    // dialogKey is a dialog's key: its id, or the x-data component around
    // it.
    function dialogKeyOf(d) {
      if (d.id) {
        return d.id;
      }
      const root = d.parentElement && d.parentElement.closest("[x-data]");
      return "x-data:" + (root ? root.getAttribute("x-data") : "?");
    }

    // openDialogs opens what the current page offers (see the top).
    async function openDialogs() {
      // Folded sections (<details>) open as a click on their summary
      // would: forms in them have confirmation buttons too.
      await page.evaluate(() => document.querySelectorAll("details:not([open])").forEach((d) => {
        d.open = true;
      }));
      const dialogs = await page.locator("dialog").elementHandles();
      for (const h of dialogs) {
        const key = await h.evaluate(dialogKeyOf);
        if (key === "modal-konfirmasi") {
          continue;
        }
        await h.evaluate((d, k) => d.setAttribute("data-tour-dialog", k), key);
        const dlg = page.locator(`dialog[data-tour-dialog="${key}"]`);
        const confirms = dlg.locator("[data-confirm-action]");
        let pending = false;
        for (const b of await confirms.all()) {
          const action = ((await b.getAttribute("data-confirm-action")) || "").split(":")[0];
          if (!opened.has(`${action}@${key}`)) {
            pending = true;
          }
        }
        if (opened.has(key) && !pending) {
          continue;
        }
        if (!(await isOpen(dlg))) {
          // Its trigger: data-open-modal, or an Alpine @click in the same
          // component, outside the dialog.
          const trigger = await h.evaluate((d) => {
            let cands = [];
            if (d.id) {
              cands = Array.from(document.querySelectorAll(`[data-open-modal="${d.id}"]`));
            } else {
              const root = d.parentElement && d.parentElement.closest("[x-data]");
              if (root) {
                cands = Array.from(root.querySelectorAll("button")).filter(
                  (b) => !d.contains(b) && (b.hasAttribute("@click") || b.hasAttribute("x-on:click")),
                );
              }
            }
            const b = cands.find((x) => x.offsetParent !== null);
            if (!b) {
              return cands.length ? "hidden" : "none";
            }
            if (b.disabled) {
              return "disabled";
            }
            b.setAttribute("data-tour-trigger", "1");
            return "ok";
          });
          if (trigger !== "ok") {
            // A dialog the page opens itself comes from its prepare form.
            if (trigger === "none" && (await h.getAttribute("x-data")) === "openDialog") {
              continue;
            }
            round.notOpened.push({ key, why: `trigger ${trigger}`, page: page.url() });
            continue;
          }
          const btn = page.locator('[data-tour-trigger="1"]');
          await btn.click();
          if (!(await isOpen(dlg))) {
            // "Lepas database" opens only with a database ticked.
            const ticked = await btn.evaluate((b) => {
              const root = b.closest("[x-data]");
              const box = root && root.querySelector('input[name="databases"]:not(:checked)');
              if (!box) {
                return false;
              }
              box.checked = true;
              return true;
            });
            if (ticked) {
              await btn.click();
            }
          }
          await btn.evaluate((b) => b.removeAttribute("data-tour-trigger"));
          try {
            await page.waitForFunction((d) => d.open, h, { timeout: 3000 });
          } catch (e) {
            problem(`dialog ${key} did not open on ${page.url()}`);
            continue;
          }
        }
        if (!opened.has(key)) {
          opened.add(key);
          round.opened.push({ key, page: page.url() });
        }
        for (const b of await confirms.all()) {
          if (!(await isOpen(dlg))) {
            break;
          }
          await openConfirm(b, key);
        }
        if (await isOpen(dlg)) {
          await page.keyboard.press("Escape");
          try {
            await page.waitForFunction((d) => !d.open, h, { timeout: 2000 });
          } catch (e) {
            problem(`dialog ${key} did not close on Escape on ${page.url()}`);
          }
        }
      }
      // Confirmation buttons on the page itself, visible ones.
      for (const b of await page.locator("[data-confirm-action]").all()) {
        const inDialog = await b.evaluate((x) => x.closest("dialog") !== null);
        if (inDialog) {
          continue;
        }
        if (!(await b.isVisible())) {
          const action = ((await b.getAttribute("data-confirm-action")) || "").split(":")[0];
          if (!opened.has(`${action}@page`)) {
            round.notOpened.push({ key: `${action}@page`, why: "button hidden", page: page.url() });
          }
          continue;
        }
        await openConfirm(b, "page");
      }
    }

    // prepareForms clicks each form posting to ".../prepare" (Resync
    // ulang, Ulangi of a job that drops data) whose dialog the tour has
    // not opened: the page comes back with that dialog open.
    async function prepareForms(entry) {
      const forms = await page.locator('form[action$="/prepare"]').all();
      const actions = [];
      for (const f of forms) {
        actions.push(await f.getAttribute("action"));
      }
      for (const action of actions) {
        const key = "prepare:" + action.replace(/\/\d+\//, "/{id}/").replace(/\/jobs\/[^/]+\//, "/jobs/{id}/");
        if (opened.has(key)) {
          continue;
        }
        await visit(entry);
        const btn = page.locator(`form[action="${action}"] button[type="submit"]`).first();
        if (await btn.isDisabled()) {
          round.notOpened.push({ key, why: "button disabled", page: page.url() });
          continue;
        }
        await Promise.all([page.waitForURL((u) => u.searchParams.has("buka"), { timeout: 60000 }), btn.click()]);
        await settle();
        opened.add(key);
        round.opened.push({ key, page: page.url() });
        round.visited.push({ path: new URL(page.url()).pathname + new URL(page.url()).search, pattern: entry.pattern,
          status: 200, url: page.url(), csp: "(after a post)", type: "text/html" });
        await openDialogs();
      }
    }

    async function tour(entries) {
      for (const entry of entries) {
        const html = await visit(entry);
        if (html && (entry.expect || 200) === 200) {
          await openDialogs();
          await prepareForms(entry);
        }
      }
      current = null;
    }

    async function login() {
      await page.goto(`${base}/login`);
      await page.fill("#username", "admin");
      await page.fill('input[name="password"]', password);
      await Promise.all([page.waitForURL(`${base}/`), page.click('button:text-is("Masuk")')]);
      await settle();
    }

    console.log("SIAP");
    const rl = readline.createInterface({ input: process.stdin });
    for await (const line of rl) {
      const cmd = JSON.parse(line);
      round = { visited: [], opened: [], notOpened: [], problems: [] };
      if (cmd.end) {
        break;
      }
      try {
        if (cmd.login) {
          await login();
        } else if (cmd.tour) {
          await tour(cmd.tour);
        }
      } catch (e) {
        problem(`the tour stopped on ${page.url()}: ${e.stack || e}`);
      }
      console.log("SELESAI " + JSON.stringify(round));
    }
    rl.close();
    process.stdin.destroy();
  } finally {
    await browser.close();
  }
}

main().catch((e) => {
  console.error(e.stack || String(e));
  process.exit(1);
});
