import { test, expect, Page } from "@playwright/test";
import { spawn, ChildProcess } from "child_process";
import * as fs from "fs";
import * as os from "os";
import * as path from "path";

// These tests start their own xTeVe instance (bin/xteve, built by `make build`)
// with an empty config directory and offline fixtures, so they are independent
// of any server already running on the default port.
//
// Every page is loaded with listeners for console errors, uncaught exceptions
// and Content-Security-Policy violations. Any of those fails the test, which
// catches inline event handlers or inline scripts that the CSP blocks.

const PORT = 34455;
const BASE = `http://127.0.0.1:${PORT}`;
const ROOT = path.resolve(__dirname, "..");
const FIXTURES = path.join(__dirname, "fixtures");

test.describe.configure({ mode: "serial" });

let server: ChildProcess | undefined;
let configDir = "";
let serverLog = "";

async function waitForServer(url: string, timeoutMs: number): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(url);
      if (res.ok) {
        return;
      }
    } catch {
      // not up yet
    }
    await new Promise((r) => setTimeout(r, 250));
  }
  throw new Error(`xTeVe did not start at ${url}\n${serverLog}`);
}

test.beforeAll(async () => {
  test.setTimeout(60_000);
  const binary = path.join(ROOT, "bin", "xteve");
  if (!fs.existsSync(binary)) {
    throw new Error(`${binary} not found: run "make build" first`);
  }
  configDir = fs.mkdtempSync(path.join(os.tmpdir(), "xteve-csp-"));
  server = spawn(binary, [`-port=${PORT}`, `-config=${configDir}`], {
    cwd: configDir,
    stdio: ["ignore", "pipe", "pipe"],
  });
  server.stdout?.on("data", (d) => (serverLog += d));
  server.stderr?.on("data", (d) => (serverLog += d));
  await waitForServer(`${BASE}/web/`, 30_000);
});

test.afterAll(async () => {
  if (server && server.exitCode === null) {
    const exited = new Promise((r) => server!.once("exit", r));
    server.kill("SIGTERM");
    await Promise.race([exited, new Promise((r) => setTimeout(r, 5000))]);
  }
  if (configDir) {
    fs.rmSync(configDir, { recursive: true, force: true });
  }
});

/** Records console errors, page errors and CSP violations for a page. */
function trackProblems(page: Page): string[] {
  const problems: string[] = [];
  // Init scripts are injected by the browser driver and are not subject to
  // the page's CSP, so this listener is installed on every document.
  page.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (e) => {
      console.error(
        `CSP violation: ${e.violatedDirective} blocked ${e.blockedURI} ` +
          `(sample: ${e.sample}) at ${e.sourceFile}:${e.lineNumber}`,
      );
    });
  });
  page.on("console", (msg) => {
    // The browser's implicit /favicon.ico request is not made by the UI.
    if (
      msg.type() === "error" &&
      !msg.location().url.endsWith("/favicon.ico")
    ) {
      problems.push(`console.error: ${msg.text()} (${msg.location().url})`);
    }
  });
  page.on("pageerror", (err) => problems.push(`pageerror: ${err.message}`));
  // Any unexpected alert() is a failure too; dismiss it so the test proceeds.
  page.on("dialog", async (dialog) => {
    problems.push(`dialog (${dialog.type()}): ${dialog.message()}`);
    // The page may already be navigating away.
    await dialog.dismiss().catch(() => {});
  });
  return problems;
}

const popup = (page: Page) => page.locator("#popup");
const popupContent = (page: Page) => page.locator("#popup-custom");

async function expectPopupOpen(page: Page) {
  await expect(popup(page)).toHaveClass("block");
}

async function closePopup(page: Page) {
  await popupContent(page)
    .locator('input[name="cancel"][value="Cancel"]')
    .click();
  await expect(popup(page)).toHaveClass("none");
}

async function openMenu(page: Page, label: string) {
  await page.locator("#main-menu li", { hasText: label }).click();
  await expect(page.locator("#content h3, #content h4").first()).toBeVisible();
}

async function waitIdle(page: Page) {
  await expect(page.locator("#loading")).toHaveClass("none");
}

test("configuration wizard", async ({ page }) => {
  const problems = trackProblems(page);
  await page.goto(`${BASE}/web/`);

  const next = page.locator("#next");
  await expect(next).toBeVisible();

  // Tuner
  await expect(page.locator("select#tuner")).toBeVisible();
  await page.locator("select#tuner").selectOption("2");
  await next.click();

  // EPG source
  await expect(page.locator("select#epgSource")).toBeVisible();
  await page.locator("select#epgSource").selectOption("XEPG");
  await next.click();

  // M3U
  await page.locator("input#m3u").fill(path.join(FIXTURES, "channels.m3u"));
  await next.click();

  // XMLTV; finishing the wizard sends the browser to the main UI.
  await page.locator("input#xmltv").fill(path.join(FIXTURES, "guide.xml"));
  await next.click();

  await expect(page.locator("#main-menu li").first()).toBeVisible({
    timeout: 30_000,
  });
  await waitIdle(page);

  expect(problems).toEqual([]);
});

test("main UI pages and popups", async ({ page }) => {
  const problems = trackProblems(page);
  await page.goto(`${BASE}/web/`);
  await expect(page.locator("#main-menu li").first()).toBeVisible();
  await waitIdle(page);

  // Playlist: open an existing playlist, then the "new" flow.
  await openMenu(page, "Playlist");
  const playlistRow = page.locator("#content_table tr").nth(1);
  await expect(playlistRow).toBeVisible();
  await playlistRow.click();
  await expectPopupOpen(page);
  await expect(
    popupContent(page).locator('input[name="file.source"]'),
  ).toHaveValue(path.join(FIXTURES, "channels.m3u"));
  await closePopup(page);

  await page.locator('#content input[type="button"][value="New"]').click();
  await expectPopupOpen(page);
  await popupContent(page)
    .locator("select#type")
    .selectOption({ label: "HDHomeRun" });
  await popupContent(page).locator("#next").click();
  await expect(popupContent(page).locator("h3")).toHaveText("HDHR");
  await popupContent(page).locator('input[name="back"]').click();
  await expect(popupContent(page).locator("select#type")).toBeVisible();
  await popupContent(page).locator("#next").click();
  await expect(popupContent(page).locator("h3")).toHaveText("M3U");
  await closePopup(page);

  // Filter: "new" flow with the type select driving the Next button.
  await openMenu(page, "Filter");
  await page.locator('#content input[type="button"][value="New"]').click();
  await expectPopupOpen(page);
  await popupContent(page)
    .locator('select[name="type"]')
    .selectOption({ index: 1 });
  await popupContent(page).locator("#next").click();
  await expect(popupContent(page).locator("h3")).toContainText("FILTER");
  await expect(popupContent(page).locator('input[name="type"]')).toHaveValue(
    "custom-filter",
  );
  await closePopup(page);

  // XMLTV
  await openMenu(page, "XMLTV");
  await page.locator("#content_table tr").nth(1).click();
  await expectPopupOpen(page);
  await closePopup(page);

  // Mapping
  await openMenu(page, "Mapping");
  await waitIdle(page);
  const rows = page.locator("#content_table tr");
  await expect(rows).toHaveCount(4);

  // Sort by channel name, then back to channel number.
  const header = rows.first();
  await header.locator("td", { hasText: "Channel Name" }).click();
  await expect(header.locator("td", { hasText: "Channel Name" })).toHaveClass(
    "sortThis",
  );
  await header.locator("td", { hasText: "Ch. No." }).click();

  // Search filters rows.
  const search = page.locator("#searchMapping");
  await search.fill("Sports");
  await search.press("Enter");
  await expect(rows.filter({ hasText: "O'Brien" })).toBeVisible();
  await expect(rows.filter({ hasText: "News One" })).toBeHidden();
  await search.fill("");
  await search.press("Enter");
  await expect(rows.filter({ hasText: "News One" })).toBeVisible();

  // Bulk edit toggles checkboxes, and the header checkbox selects all.
  await page.locator('#content input[value="Bulk Edit"]').click();
  await header.locator('input[type="checkbox"]').check();
  await expect(rows.nth(1).locator('input[type="checkbox"]')).toBeChecked();
  await page.locator('#content input[value="Bulk Edit"]').click();
  await expect(rows.nth(1).locator('input[type="checkbox"]')).not.toBeChecked();

  // Channel number input.
  const sportsRow = rows.filter({ hasText: "O'Brien" });
  await sportsRow.locator("input[type=text]").fill("2000");
  await sportsRow.locator("input[type=text]").press("Tab");
  await expect(sportsRow.locator("input[type=text]")).toHaveValue("2000");

  // Open the mapping popup for the channel whose name contains a quote; its
  // handlers must work without string-built JavaScript.
  await sportsRow.locator("td", { hasText: "O'Brien" }).first().click();
  await expectPopupOpen(page);
  const p = popupContent(page);

  const nameInput = p.locator('input[name="x-name"]');
  await nameInput.fill("O'Brien's Sports HD");
  await nameInput.press("Tab");
  await expect(nameInput).toHaveClass("changed");

  const groupCb = p.locator('input[name="x-update-channel-group"]');
  const groupInput = p.locator('input[name="x-group-title"]');
  await groupCb.check();
  await expect(groupInput).toBeDisabled();
  await groupCb.uncheck();
  await expect(groupInput).toBeEnabled();

  const xmltvSelect = p.locator("#popup-xmltv");
  // The wizard names its XMLTV source "XMLTV".
  await xmltvSelect.selectOption({ label: "XMLTV" });
  await expect(xmltvSelect).toHaveClass("changed");
  const xmltvId = p.locator("#xmltv-id-picker-input");
  await expect(xmltvId).toHaveClass(/changed/);
  await xmltvId.fill("sports.two");
  await xmltvId.press("Tab");
  await expect(xmltvId).toHaveClass("changed");
  await expect(p.locator("#active")).toBeChecked();

  const updateIcon = p.locator("#update-icon");
  await updateIcon.click();
  await expect(updateIcon).toHaveClass("changed");

  await p.locator("#active").uncheck();
  await p.locator("#active").check();

  await p.locator('input[name="save"][value="Done"]').click();
  await expect(popup(page)).toHaveClass("none");
  await expect(sportsRow).toHaveClass("activeEPG");
  await expect(sportsRow).toContainText("O'Brien's Sports HD");

  // Save the mapping to the server.
  await page.locator('#content input[type="button"][value="Save"]').click();
  await waitIdle(page);

  // Users
  // (Only listed when web authentication is on; covered by the login test.)

  // Settings: changed inputs are tracked through an event listener.
  await openMenu(page, "Settings");
  const update = page.locator('#content_settings input[name="update"]');
  await update.fill("0000,1200");
  await update.press("Tab");
  await expect(update).toHaveClass("changed");

  // Log
  await openMenu(page, "Log");
  await expect(page.locator("#content_log pre").first()).toBeVisible();

  expect(problems).toEqual([]);
});

async function login(page: Page, password: string) {
  await expect(page.locator("#submit")).toHaveValue("Login");
  await page.locator("#username").fill("admin");
  await page.locator("#password").fill(password);
  await page.locator("#submit").click();
}

/** Expects the main UI with a working, authenticated server connection. */
async function expectLoggedIn(page: Page) {
  await expect(
    page.locator("#main-menu li", { hasText: "Users" }),
  ).toBeVisible();
  await waitIdle(page);
  await expect(page.locator("#submit")).toHaveCount(0);
}

test("login, users and logout", async ({ page }) => {
  const problems = trackProblems(page);
  await page.goto(`${BASE}/web/`);
  await expect(page.locator("#main-menu li").first()).toBeVisible();
  await waitIdle(page);

  // Turn on web authentication through the settings page.
  await openMenu(page, "Settings");
  await page
    .locator('#content_settings input[name="authentication.web"]')
    .check();
  await page.locator('#content input[type="button"][value="Save"]').click();

  // The server asks the page to reload, which shows the first-user form.
  await expect(page.locator('input[name="confirm"]')).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.locator("#submit")).toHaveValue("Create Account");

  // Submitting with empty fields is rejected client-side.
  await page.locator("#submit").click();
  await expect(page.locator("#username")).toHaveCSS(
    "border-color",
    "rgb(255, 0, 0)",
  );

  await page.locator("#username").fill("admin");
  await page.locator("#password").fill("correct horse battery staple");
  await page
    .locator('input[name="confirm"]')
    .fill("correct horse battery staple");
  await page.locator("#submit").click();
  await expectLoggedIn(page);

  // The session cookie is HttpOnly, sent to every UI endpoint, and not
  // readable by page script.
  const cookies = await page.context().cookies();
  const token = cookies.filter((c) => c.name === "Token");
  expect(token).toHaveLength(1);
  expect(token[0]).toMatchObject({ path: "/", httpOnly: true });
  expect(await page.evaluate(() => document.cookie)).not.toContain("Token");

  // Several server round trips in a row keep the session alive.
  await openMenu(page, "Users");
  await page.locator("#content_table tr").nth(1).click();
  await expectPopupOpen(page);
  const webCb = popupContent(page).locator('input[name="authentication.web"]');
  await expect(webCb).toBeChecked();
  // The default user cannot remove their own web access.
  await webCb.click();
  await expect(webCb).toBeChecked();
  await closePopup(page);
  await openMenu(page, "Playlist");
  await waitIdle(page);
  await page.reload();
  await expectLoggedIn(page);

  // Log out through the menu; the session must be gone server-side too.
  const tokenBeforeLogout = (await page.context().cookies()).find(
    (c) => c.name === "Token",
  )!.value;
  await page.locator("#main-menu li", { hasText: "Logout" }).click();
  await expect(page.locator("#submit")).toHaveValue("Login");
  await page
    .context()
    .addCookies([{ name: "Token", value: tokenBeforeLogout, url: BASE }]);
  await page.reload();
  await expect(page.locator("#submit")).toHaveValue("Login");

  // A wrong password is rejected, the right one logs in.
  await login(page, "wrong");
  await expect(page.locator("#err")).not.toBeEmpty();
  await login(page, "correct horse battery staple");
  await expectLoggedIn(page);

  expect(problems).toEqual([]);
});
