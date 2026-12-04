import { test, expect, Page } from "@playwright/test";
import * as fs from "fs";
import * as os from "os";
import * as path from "path";
import {
  FIXTURES,
  closePopup,
  completeWizard,
  expectPopupOpen,
  openMenu,
  popup,
  popupContent,
  trackProblems,
  useXteveServer,
  waitIdle,
} from "./helpers";

// Untrusted data (M3U/XMLTV content, file paths, user input, server-reported
// values) must be rendered as text, never parsed as HTML. Each value below
// carries an element with class "xss-probe": if the UI ever parses it, the
// element exists in the DOM and the test fails. The CSP would stop script in
// such markup, but HTML injection alone can still deface or phish.

test.describe.configure({ mode: "serial" });

const BASE = useXteveServer(34456);

const CHANNEL = "<b class=xss-probe>Evil</b> One";
const GROUP = "<b class=xss-probe>Group</b>";
const TYPED = "<b class=xss-probe>Typed</b>";
const SERVER_VALUE = "<b class=xss-probe>Server</b>";

let tempDir = "";
// Not closed, as a path cannot contain "/" in a file name. The server logs
// this path, so it also reaches the log view.
const M3U_NAME = "evil<b class=xss-probe>.m3u";

test.beforeAll(() => {
  tempDir = fs.mkdtempSync(path.join(os.tmpdir(), "xteve-xss-"));
  fs.copyFileSync(
    path.join(FIXTURES, "hostile.m3u"),
    path.join(tempDir, M3U_NAME),
  );
});

test.afterAll(() => {
  fs.rmSync(tempDir, { recursive: true, force: true });
});

async function expectNoInjectedMarkup(page: Page) {
  await expect(page.locator(".xss-probe")).toHaveCount(0);
}

/** Expects text to be shown literally (as text, not markup). */
async function expectLiteral(page: Page, text: string) {
  await expect(page.getByText(text).first()).toBeVisible();
}

test("setup with hostile playlist", async ({ page }) => {
  const problems = trackProblems(page);
  await completeWizard(
    page,
    BASE,
    path.join(tempDir, M3U_NAME),
    path.join(FIXTURES, "guide.xml"),
  );
  await expectNoInjectedMarkup(page);
  expect(problems).toEqual([]);
});

test("untrusted data is rendered as text", async ({ page }) => {
  const problems = trackProblems(page);
  await page.goto(`${BASE}/web/`);
  await expect(page.locator("#main-menu li").first()).toBeVisible();
  await waitIdle(page);

  // Mapping table and popup: channel name and group title from the M3U.
  await openMenu(page, "Mapping");
  await waitIdle(page);
  const row = page.locator("#content_table tr").nth(1);
  await expect(row).toContainText(CHANNEL);
  await expect(row).toContainText(GROUP);
  await expectNoInjectedMarkup(page);

  await row.locator("td", { hasText: CHANNEL }).first().click();
  await expectPopupOpen(page);
  await expect(
    popupContent(page).locator("pre", { hasText: CHANNEL }),
  ).toBeVisible();
  await expect(
    popupContent(page).locator("pre", { hasText: GROUP }),
  ).toBeVisible();
  await expectNoInjectedMarkup(page);

  // Values typed in the popup are written back into the table on "Done".
  const p = popupContent(page);
  await p.locator('input[name="x-name"]').fill(TYPED);
  await p.locator('input[name="x-name"]').press("Tab");
  await p.locator('input[name="x-group-title"]').fill(TYPED);
  await p.locator('input[name="x-group-title"]').press("Tab");
  await p.locator('input[name="update-channel-name-regex"]').fill(TYPED);
  await p.locator('input[name="update-channel-name-regex"]').press("Tab");
  await p.locator('input[name="x-timeshift"]').fill(TYPED);
  await p.locator('input[name="x-timeshift"]').press("Tab");
  await p.locator('input[name="save"][value="Done"]').click();
  await expect(popup(page)).toHaveClass("none");
  await expect(row.locator("p", { hasText: TYPED })).toHaveCount(4);
  await expectNoInjectedMarkup(page);

  // Playlist name, typed by the user and listed in the playlist table.
  await openMenu(page, "Playlist");
  await page.locator("#content_table tr").nth(1).click();
  await expectPopupOpen(page);
  await popupContent(page).locator('input[name="name"]').fill(TYPED);
  await popupContent(page).locator('input[name="save"][value="Save"]').click();
  await waitIdle(page);
  await openMenu(page, "Playlist");
  await expect(page.locator("#content_table tr").nth(1)).toContainText(TYPED);
  await expectNoInjectedMarkup(page);

  // A group filter: its name and the M3U group are listed in the filter table.
  await openMenu(page, "Filter");
  await page.locator('#content input[type="button"][value="New"]').click();
  await popupContent(page).locator("#next").click();
  const groups = popupContent(page).locator('select[name="filter"]');
  await expect(groups.locator("option", { hasText: GROUP })).toHaveCount(1);
  await groups.selectOption({ index: 0 });
  await popupContent(page).locator('input[name="name"]').fill(TYPED);
  await popupContent(page).locator('input[name="save"][value="Save"]').click();
  await waitIdle(page);
  await openMenu(page, "Filter");
  const filterRow = page.locator("#content_table tr").nth(1);
  await expect(filterRow).toContainText(TYPED);
  await expect(filterRow).toContainText(GROUP);
  await expectNoInjectedMarkup(page);

  // Log lines echo file paths and provider data.
  await openMenu(page, "Log");
  await expectLiteral(page, M3U_NAME);
  await expectNoInjectedMarkup(page);

  expect(problems).toEqual([]);
});

test("server-reported client info is rendered as text", async ({ page }) => {
  const problems = trackProblems(page);

  // Values such as the DVR address are built from the request's Host header,
  // which any client controls. Stand in for a poisoned value by rewriting the
  // server's reply.
  await page.routeWebSocket(/\/data\//, (ws) => {
    const server = ws.connectToServer();
    server.onMessage((message) => {
      const response = JSON.parse(message.toString());
      if (response.clientInfo) {
        response.clientInfo.DVR = SERVER_VALUE;
        response.clientInfo.version = SERVER_VALUE;
        response.clientInfo["m3u-url"] = `${SERVER_VALUE}\nsecond line`;
      }
      ws.send(JSON.stringify(response));
    });
  });

  await page.goto(`${BASE}/web/`);
  await expect(page.locator("#main-menu li").first()).toBeVisible();
  await waitIdle(page);

  await expect(page.locator("#DVR")).toHaveText(SERVER_VALUE);
  await expect(page.locator("#version")).toHaveText(SERVER_VALUE);
  // Newlines in server values become line breaks, without parsing markup.
  await expect(page.locator("#m3u-url")).toHaveText(
    `${SERVER_VALUE}second line`,
  );
  await expect(page.locator("#m3u-url br")).toHaveCount(1);
  await expectNoInjectedMarkup(page);

  expect(problems).toEqual([]);
});
