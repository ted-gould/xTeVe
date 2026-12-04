import { test, expect, Page } from "@playwright/test";
import { spawn, ChildProcess } from "child_process";
import * as fs from "fs";
import * as os from "os";
import * as path from "path";

// Shared helpers for UI tests that start their own xTeVe instance
// (bin/xteve, built by `make build`) with an empty config directory and
// offline fixtures, so they are independent of any server already running on
// the default port.

export const ROOT = path.resolve(__dirname, "..");
export const FIXTURES = path.join(__dirname, "fixtures");

/**
 * Registers beforeAll/afterAll hooks that run a private xTeVe on port, and
 * returns its base URL. Call at the top level of a spec file.
 */
export function useXteveServer(port: number): string {
  const base = `http://127.0.0.1:${port}`;
  let server: ChildProcess | undefined;
  let configDir = "";
  let serverLog = "";

  test.beforeAll(async () => {
    test.setTimeout(60_000);
    const binary = path.join(ROOT, "bin", "xteve");
    if (!fs.existsSync(binary)) {
      throw new Error(`${binary} not found: run "make build" first`);
    }
    configDir = fs.mkdtempSync(path.join(os.tmpdir(), "xteve-ui-"));
    server = spawn(binary, [`-port=${port}`, `-config=${configDir}`], {
      cwd: configDir,
      stdio: ["ignore", "pipe", "pipe"],
    });
    server.stdout?.on("data", (d) => (serverLog += d));
    server.stderr?.on("data", (d) => (serverLog += d));
    await waitForServer(`${base}/web/`, 30_000, () => serverLog);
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

  return base;
}

async function waitForServer(
  url: string,
  timeoutMs: number,
  log: () => string,
): Promise<void> {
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
  throw new Error(`xTeVe did not start at ${url}\n${log()}`);
}

/**
 * Records console errors, page errors, alerts and Content-Security-Policy
 * violations for a page. Tests assert the returned list stays empty.
 */
export function trackProblems(page: Page): string[] {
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

export const popup = (page: Page) => page.locator("#popup");
export const popupContent = (page: Page) => page.locator("#popup-custom");

export async function expectPopupOpen(page: Page) {
  await expect(popup(page)).toHaveClass("block");
}

export async function closePopup(page: Page) {
  await popupContent(page)
    .locator('input[name="cancel"][value="Cancel"]')
    .click();
  await expect(popup(page)).toHaveClass("none");
}

export async function openMenu(page: Page, label: string) {
  await page.locator("#main-menu li", { hasText: label }).click();
  await expect(page.locator("#content h3, #content h4").first()).toBeVisible();
}

export async function waitIdle(page: Page) {
  await expect(page.locator("#loading")).toHaveClass("none");
}

/**
 * Completes the first-run configuration wizard through the UI and waits for
 * the main UI.
 */
export async function completeWizard(
  page: Page,
  base: string,
  m3uPath: string,
  xmltvPath: string,
) {
  await page.goto(`${base}/web/`);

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
  await page.locator("input#m3u").fill(m3uPath);
  await next.click();

  // XMLTV; finishing the wizard sends the browser to the main UI.
  await page.locator("input#xmltv").fill(xmltvPath);
  await next.click();

  await expect(page.locator("#main-menu li").first()).toBeVisible({
    timeout: 30_000,
  });
  await waitIdle(page);
}
