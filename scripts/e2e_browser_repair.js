// Browser check of "Perbaiki pengaturan tersimpan" (spec 5.4 item 4), the
// second dialog on the master page whose button asks the heavy password
// confirmation of unlock_master (the first is Buka kunci master's), run by
// TestE2EBrowserRepairDialog (internal/panel/e2e_browser_test.go, build tag
// e2e_browser), which starts a panel whose master stores read_only ON and
// passes:
//   BASE         the panel's https URL
//   PASSWORD     admin's password
//   MASTER_ID    the master server's id
//   MASTER_NAME  its name
//   T20          the master page's warning (T20)
//   REPAIR_TEXT  the confirmation text of "Ya, perbaiki"
//   T20B         the notice after the repair (T20b)
// In Chromium it logs in, opens the master page (T20 shown), clicks
// "Perbaiki pengaturan tersimpan", then "Ya, perbaiki": the repair dialog
// closes under the password confirmation, which shows REPAIR_TEXT under
// "Konfirmasi dengan kata sandi" and keeps Konfirmasi disabled until the
// master's name is typed. With the name and the password the unlock form
// is posted with repair=1, a confirm_token and the typed confirm_name, and
// the page shows T20B. It prints the page's path and query. Any console
// error, failed or blocked request, or answer of 400 or more fails it.
// Needs Node with the playwright package and its Chromium.
"use strict";
const { chromium } = require("playwright");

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
  const id = need("MASTER_ID");
  const name = need("MASTER_NAME");
  const t20 = need("T20");
  const repairText = need("REPAIR_TEXT");
  const t20b = need("T20B");
  const masterURL = `${base}/masters/${id}`;
  const unlockURL = `${masterURL}/unlock`;

  const browser = await chromium.launch();
  try {
    // The panel's certificate comes from its own CA, which this browser
    // does not have installed.
    const context = await browser.newContext({ ignoreHTTPSErrors: true });
    const page = await context.newPage();
    const pageErrors = [];
    page.on("pageerror", (e) => pageErrors.push(e.message));
    const problems = [];
    page.on("console", (m) => {
      if (m.type() === "error") {
        problems.push(`console error: ${m.text()} (${(m.location() || {}).url || ""})`);
      }
    });
    page.on("requestfailed", (r) => {
      const why = (r.failure() || {}).errorText || "";
      if (why !== "net::ERR_ABORTED") {
        problems.push(`request failed: ${r.method()} ${r.url()}: ${why}`);
      }
    });
    page.on("response", (r) => {
      if (r.status() >= 400) {
        problems.push(`answer ${r.status()}: ${r.request().method()} ${r.url()}`);
      }
    });

    await page.goto(`${base}/login`);
    await page.fill("#username", "admin");
    await page.fill('input[name="password"]', password);
    await Promise.all([page.waitForURL(`${base}/`), page.click('button:text-is("Masuk")')]);

    await page.goto(masterURL);
    await page.getByText(t20, { exact: true }).waitFor();
    await page.getByRole("button", { name: "Perbaiki pengaturan tersimpan", exact: true }).click();
    const repair = page.locator("#modal-repair");
    await repair.waitFor({ state: "visible" });
    await repair.getByRole("button", { name: "Ya, perbaiki", exact: true }).click();

    const confirm = page.locator("#modal-konfirmasi");
    await confirm.waitFor({ state: "visible" });
    if (await repair.evaluate((d) => d.open)) {
      throw new Error("the repair dialog is still open under the confirmation");
    }
    const heading = ((await confirm.locator("h2").textContent()) || "").trim();
    if (heading !== "Konfirmasi dengan kata sandi") {
      throw new Error(`the confirmation's heading is ${JSON.stringify(heading)}`);
    }
    const text = ((await confirm.locator("p").first().textContent()) || "").trim();
    if (text !== repairText) {
      throw new Error(`the confirmation says ${JSON.stringify(text)}, want ${JSON.stringify(repairText)}`);
    }
    const ok = confirm.getByRole("button", { name: "Konfirmasi" });
    // Destructive: the pink button.
    if (!((await ok.getAttribute("class")) || "").includes("btn-error")) {
      throw new Error("the confirm button is not btn-error");
    }
    await confirm.locator('input[type="password"]').fill(password);
    if (!(await ok.isDisabled())) {
      throw new Error("Konfirmasi is enabled before the master's name is typed");
    }
    await confirm.locator('input[x-ref="typed"]').fill(name);
    const posted = page.waitForRequest((r) => r.method() === "POST" && r.url() === unlockURL);
    await ok.click();
    const req = await posted;
    const form = new URLSearchParams(req.postData() || "");
    if (form.get("repair") !== "1") {
      throw new Error("the unlock form was posted without repair=1: " + req.postData());
    }
    if (!/^\S{16,}$/.test(form.get("confirm_token") || "")) {
      throw new Error("the unlock form was posted without a confirm_token: " + req.postData());
    }
    if (form.get("confirm_name") !== name) {
      throw new Error("the unlock form was posted with confirm_name " + form.get("confirm_name"));
    }
    if (form.has("password")) {
      throw new Error("the password went into the unlock form");
    }
    await page.waitForURL((u) => u.pathname === `/masters/${id}` && u.searchParams.has("pesan"));
    await page.getByText(t20b, { exact: true }).waitFor();
    if (pageErrors.length !== 0) {
      throw new Error("script errors on the page: " + pageErrors.join("; "));
    }
    await page.waitForLoadState("load");
    if (problems.length !== 0) {
      throw new Error("the pages had errors:\n" + problems.join("\n"));
    }
    const u = new URL(page.url());
    console.log(u.pathname + u.search);
  } finally {
    await browser.close();
  }
}

main().catch((e) => {
  console.error(e.stack || String(e));
  process.exit(1);
});
