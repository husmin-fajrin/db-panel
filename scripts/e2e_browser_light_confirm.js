// Browser check of the confirmation of a light action (spec 5.1, the
// password window), run by TestE2EBrowserLightConfirm
// (internal/panel/e2e_browser_test.go, build tag e2e_browser), which starts
// a panel with a master and a replica and passes:
//   BASE          the panel's https URL
//   PASSWORD      admin's password
//   REPLICA_ID    the replica server's id
//   T30           the Stop replika dialog's text (T30) for that replica
//   T2            the dialog's sentence when it asks for the password (T2)
//   HEADING_WINDOW   the dialog's heading while it asks no password (P34)
//   HEADING_PASSWORD the dialog's heading once it asks for the password
// In Chromium it logs in (the password window opens), clicks "Stop replika"
// on the replica page, then "Ya, stop": the confirmation dialog shows T30
// with no password field, and Konfirmasi posts the stop form with a
// confirmation token and no password. It then starts the replica again
// (Start replika asks for nothing), prints "MAJUKAN" and waits for a line
// on its standard input: the test moves the panel's session clock 10
// minutes on. The same dialog now shows T30 without the password field;
// Konfirmasi brings the password field with T2 (the panel answered
// need_password), and with the password the form is posted with a token.
// The dialog's heading is HEADING_WINDOW while it asks no password and
// HEADING_PASSWORD once the password field shows.
// It prints "selesai". Any console error, failed or blocked request, or
// answer of 400 or more fails it, except the one 401 of POST /confirm it
// provokes outside the window. Needs Node with the playwright package and
// its Chromium.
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

// nextLine resolves with the next line of standard input, then lets go
// of it: an open standard input keeps node running after main, and the
// test closes its end only once node has exited.
function nextLine() {
  return new Promise((resolve) => {
    const rl = readline.createInterface({ input: process.stdin });
    rl.once("line", (l) => {
      rl.close();
      process.stdin.destroy();
      resolve(l);
    });
  });
}

async function main() {
  const base = need("BASE");
  const password = need("PASSWORD");
  const id = need("REPLICA_ID");
  const t30 = need("T30");
  const t2 = need("T2");
  const headingWindow = need("HEADING_WINDOW");
  const headingPassword = need("HEADING_PASSWORD");
  const replicaURL = `${base}/replicas/${id}`;
  const stopURL = `${replicaURL}/stop`;
  const confirmURL = `${base}/confirm`;

  const browser = await chromium.launch();
  try {
    // The panel's certificate comes from its own CA, which this browser
    // does not have installed.
    const context = await browser.newContext({ ignoreHTTPSErrors: true });
    const page = await context.newPage();
    const pageErrors = [];
    page.on("pageerror", (e) => pageErrors.push(e.message));
    // needPassword marks the step whose POST /confirm is answered 401 on
    // purpose; requests a navigation cuts off end net::ERR_ABORTED.
    let needPassword = false;
    const problems = [];
    page.on("console", (m) => {
      if (m.type() !== "error") {
        return;
      }
      const at = (m.location() || {}).url || "";
      if (needPassword && at === confirmURL && m.text().startsWith("Failed to load resource")) {
        return;
      }
      problems.push(`console error: ${m.text()} (${at})`);
    });
    page.on("requestfailed", (r) => {
      const why = (r.failure() || {}).errorText || "";
      if (why === "net::ERR_ABORTED") {
        return;
      }
      problems.push(`request failed: ${r.method()} ${r.url()}: ${why}`);
    });
    page.on("response", (r) => {
      if (r.status() < 400) {
        return;
      }
      if (needPassword && r.status() === 401 && r.url() === confirmURL && r.request().method() === "POST") {
        return;
      }
      problems.push(`answer ${r.status()}: ${r.request().method()} ${r.url()}`);
    });
    const confirmPosts = [];
    page.on("request", (r) => {
      if (r.method() === "POST" && r.url() === confirmURL) {
        confirmPosts.push(new URLSearchParams(r.postData() || ""));
      }
    });

    await page.goto(`${base}/login`);
    await page.fill("#username", "admin");
    await page.fill('input[name="password"]', password);
    await Promise.all([page.waitForURL(`${base}/`), page.click('button:text-is("Masuk")')]);

    const confirm = page.locator("#modal-konfirmasi");
    const passwordField = confirm.locator('input[type="password"]');
    const note = confirm.getByText(t2, { exact: true });

    // wantHeading checks the dialog's heading.
    async function wantHeading(when, want) {
      const got = ((await confirm.locator("h2").textContent()) || "").trim();
      if (got !== want) {
        throw new Error(`${when}: the dialog's heading is ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
      }
    }

    // openStop opens Stop replika's confirmation dialog on the replica
    // page and checks its text: T30, no password field, no T2.
    async function openStop(when) {
      await page.goto(replicaURL);
      await page.getByRole("button", { name: "Stop replika", exact: true }).click();
      const stop = page.locator("#modal-stop");
      await stop.waitFor({ state: "visible" });
      await stop.getByRole("button", { name: "Ya, stop" }).click();
      await confirm.waitFor({ state: "visible" });
      const text = (await confirm.locator("p").first().textContent()) || "";
      if (text.trim() !== t30) {
        throw new Error(`${when}: the dialog says ${JSON.stringify(text)}, want T30 ${JSON.stringify(t30)}`);
      }
      if (await passwordField.isVisible()) {
        throw new Error(`${when}: the dialog shows the password field before Konfirmasi`);
      }
      if (await note.isVisible()) {
        throw new Error(`${when}: the dialog shows T2 before Konfirmasi`);
      }
      await wantHeading(when, headingWindow);
    }

    // submitStop presses Konfirmasi and waits for the stop form's post;
    // the post must carry a token and no password.
    async function submitStop(when) {
      const posted = page.waitForRequest((r) => r.method() === "POST" && r.url() === stopURL);
      await confirm.getByRole("button", { name: "Konfirmasi" }).click();
      const req = await posted;
      const form = new URLSearchParams(req.postData() || "");
      if (!/^\S{16,}$/.test(form.get("confirm_token") || "")) {
        throw new Error(`${when}: the stop form was posted without a confirm_token: ${req.postData()}`);
      }
      if (form.has("password")) {
        throw new Error(`${when}: the password went into the stop form`);
      }
      // The page is already at the replica's URL: only the redirect's
      // notice tells that the post was answered.
      await page.waitForURL((u) => u.pathname === `/replicas/${id}` && u.searchParams.get("pesan") === "dihentikan");
    }

    // Inside the window: no password asked, the token is issued without
    // one.
    await openStop("inside the window");
    await submitStop("inside the window");
    if (confirmPosts.length !== 1 || confirmPosts[0].get("password") !== "") {
      throw new Error("inside the window POST /confirm was sent with a password or more than once");
    }

    // Start replika asks for nothing.
    await page.goto(replicaURL);
    await page.getByRole("button", { name: "Start replika", exact: true }).click();
    const start = page.locator("#modal-start");
    await start.waitFor({ state: "visible" });
    await Promise.all([page.waitForURL((u) => u.search.includes("pesan=")), start.getByRole("button", { name: "Ya, start" }).click()]);

    // The test moves the panel's session clock 10 minutes on.
    console.log("MAJUKAN");
    await nextLine();

    // Outside the window: Konfirmasi brings the password field with T2.
    await openStop("outside the window");
    needPassword = true;
    await confirm.getByRole("button", { name: "Konfirmasi" }).click();
    await passwordField.waitFor({ state: "visible" });
    await note.waitFor({ state: "visible" });
    needPassword = false;
    await wantHeading("outside the window, asking the password", headingPassword);
    if ((await confirm.locator("p[data-confirm-error]").textContent() || "").trim() !== "") {
      throw new Error("outside the window the dialog shows an error with the password field");
    }
    await passwordField.fill(password);
    await submitStop("outside the window");
    const last = confirmPosts[confirmPosts.length - 1];
    if (confirmPosts.length !== 3 || last.get("password") !== password) {
      throw new Error(`outside the window: ${confirmPosts.length} POST /confirm, the last without the password`);
    }

    if (pageErrors.length !== 0) {
      throw new Error("script errors on the page: " + pageErrors.join("; "));
    }
    await page.waitForLoadState("load");
    if (problems.length !== 0) {
      throw new Error("the pages had errors:\n" + problems.join("\n"));
    }
    console.log("selesai");
  } finally {
    await browser.close();
  }
}

main().catch((e) => {
  console.error(e.stack || String(e));
  process.exit(1);
});
