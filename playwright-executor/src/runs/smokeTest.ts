import { randomBytes, randomInt } from 'crypto';
import { Browser, chromium } from 'playwright';

export interface SmokeTestStep {
  name: string;
  ok: boolean;
  duration_ms: number;
  detail?: string;
}

export interface SmokeTestResult {
  ok: boolean;
  duration_ms: number;
  browser_version?: string;
  seed: string;
  steps: SmokeTestStep[];
  error?: string;
}

/**
 * Runs a fast, self-contained randomized Playwright headless Chromium test script
 * to verify that this worker can actually launch Chromium, render DOM, handle user
 * clicks, assert dynamic output, and capture screenshots.
 */
export async function runSmokeTest(timeoutMs = 25_000): Promise<SmokeTestResult> {
  const started = Date.now();
  const token = randomBytes(4).toString('hex');
  const a = randomInt(1, 50);
  const b = randomInt(1, 50);
  const expected = `OK:${token}:${a + b}`;
  const seed = `${token} (${a}+${b}=${a + b})`;
  const steps: SmokeTestStep[] = [];
  let browser: Browser | null = null;
  let browserVersion: string | undefined;

  const runStep = async <T>(name: string, fn: () => Promise<{ detail?: string; value?: T }>): Promise<T | undefined> => {
    const t0 = Date.now();
    try {
      const res = await fn();
      steps.push({ name, ok: true, duration_ms: Date.now() - t0, ...(res.detail ? { detail: res.detail } : {}) });
      return res.value;
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      steps.push({ name, ok: false, duration_ms: Date.now() - t0, detail: msg });
      throw err;
    }
  };

  try {
    browser = (await runStep('Launch headless Chromium', async () => {
      const br = await chromium.launch({ headless: true, timeout: timeoutMs });
      browserVersion = br.version();
      return { value: br, detail: `Chromium ${browserVersion}` };
    })) as Browser;

    const context = await browser.newContext({ viewport: { width: 800, height: 450 } });
    const page = await context.newPage();
    page.setDefaultTimeout(Math.min(10_000, timeoutMs));

    await runStep('Render randomized HTML fixture', async () => {
      const html = `<!doctype html>
<html>
  <head><title>Worker Smoke Test ${token}</title></head>
  <body style="font-family:sans-serif;padding:24px;">
    <h1 id="title">Smoke Test ${token}</h1>
    <button id="calc" type="button" onclick="document.getElementById('result').textContent='OK:${token}:' + (${a} + ${b})">Compute</button>
    <p id="result">PENDING</p>
  </body>
</html>`;
      await page.setContent(html, { waitUntil: 'domcontentloaded' });
      const title = await page.title();
      if (!title.includes(token)) throw new Error(`unexpected page title: ${title}`);
      return { detail: title };
    });

    await runStep('Click button & assert DOM state', async () => {
      await page.click('#calc');
      const text = (await page.textContent('#result'))?.trim() ?? '';
      if (text !== expected) {
        throw new Error(`expected "${expected}", got "${text}"`);
      }
      return { detail: text };
    });

    await runStep('Capture PNG screenshot', async () => {
      const buf = await page.screenshot({ type: 'png' });
      if (!buf || buf.length < 100) throw new Error('screenshot buffer too small');
      return { detail: `${Math.max(1, Math.round(buf.length / 1024))} KB PNG` };
    });

    await context.close();
    return {
      ok: true,
      duration_ms: Date.now() - started,
      browser_version: browserVersion,
      seed,
      steps,
    };
  } catch (err) {
    return {
      ok: false,
      duration_ms: Date.now() - started,
      ...(browserVersion ? { browser_version: browserVersion } : {}),
      seed,
      steps,
      error: err instanceof Error ? err.message : String(err),
    };
  } finally {
    if (browser) {
      try {
        await browser.close();
      } catch {
        /* best effort */
      }
    }
  }
}
