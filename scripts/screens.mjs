import { spawn } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";

const [binary, modules, shots] = process.argv.slice(2);
const require = createRequire(join(modules, "x.js"));
const playwright = require("playwright");
const axe = readFileSync(require.resolve("axe-core/axe.min.js"), "utf8");
const phrase = "a quiet lamp in june";
const problems = [];
const base = "http://127.0.0.1:18090";

let sitePage = "";
const site = createServer((request, response) => {
  request.resume();
  response.setHeader("Content-Type", "text/html; charset=utf-8");
  response.end(`<!doctype html><html lang="en"><title>Site</title><main><h1>Contact</h1>${request.url === "/" ? sitePage : "Thanks"}</main>`);
});
await new Promise((done) => site.listen(0, "127.0.0.1", done));
const siteAddress = `http://127.0.0.1:${site.address().port}`;

const server = spawn(binary, ["serve", "--listen", "127.0.0.1:18090", "--data", mkdtempSync(join(tmpdir(), "screens-")), "--smtp", "127.0.0.1:1",
  "--mail-from", "forms@example.org", "--min-free", "1M"], { stdio: ["ignore", "ignore", "pipe"] });
let notes = "";
server.stderr.on("data", (data) => (notes += data));

function expect(what, holds) {
  if (!holds) {
    problems.push(what);
  }
}

async function until(what, holds) {
  for (let tries = 0; tries < 300; tries++) {
    if (await holds()) {
      return;
    }
    await new Promise((done) => setTimeout(done, 100));
  }
  throw new Error(`waited in vain for ${what}`);
}

async function look(page, name) {
  const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(`${name}: ${wide} pixels too wide`, wide <= 0);
  await page.evaluate(axe);
  const found = await page.evaluate(() => axe.run());
  for (const violation of found.violations) {
    problems.push(`${name}: ${violation.id}: ${violation.nodes.map((node) => node.target.join(" ")).join(", ")}`);
  }
  mkdirSync(shots, { recursive: true });
  await page.screenshot({ path: join(shots, `${name}.png`), fullPage: true });
}

await until("a setup code", () => /Setup code: (\S+)/.test(notes));
const code = /Setup code: (\S+)/.exec(notes)[1];

const first = await playwright.chromium.launch();
const owner = await first.newPage({ viewport: { width: 1024, height: 768 } });
owner.on("console", (message) => message.type() === "error" && !message.text().includes("status of 422") && problems.push(`console: ${message.text()}`));
await owner.goto(base);
await look(owner, "setup");
await owner.fill("#code", code.toLowerCase());
await owner.fill("#password", phrase);
await owner.click("button.primary");
await look(owner, "new-form");
await owner.fill("#name", "Contact");
await owner.fill("#sites", "nonsense");
await owner.click("button.primary");
expect("a wrong site is refused", await owner.locator("#sites-error").isVisible());
await look(owner, "wrong-form");
await owner.fill("#sites", siteAddress);
await owner.fill("#recipients", "owner@example.org");
await owner.fill("#hook", "http://127.0.0.1:1/hook");
await owner.check("#uploads");
await owner.click("button.primary");
sitePage = await owner.locator("#snippet").textContent();
await owner.goto(`${base}/forms/new`);
await owner.fill("#name", "Without files, and with quite a long name that has to wrap somewhere");
await owner.fill("#sites", siteAddress);
await owner.fill("#thanks", `${siteAddress}/thanks`);
await owner.click("button.primary");
const plainForm = /action="([^"]+)"/.exec(await owner.locator("#snippet").textContent())[1];
await owner.goto(`${base}/?state=all`);
await look(owner, "empty");

const long = "Hello, is the lamp in the window still for sale? ".repeat(12) + "https://www.example.com/" + "a-very-long-path/".repeat(12);

for (const engine of ["chromium", "webkit", "firefox"]) {
  const browser = await playwright[engine].launch();
  for (const javaScriptEnabled of [true, false]) {
    const name = `${engine} ${javaScriptEnabled ? "with" : "without"} scripts`;
    const context = await browser.newContext({ javaScriptEnabled, locale: "nl-NL" });
    const visitor = await context.newPage();
    await visitor.goto(siteAddress);
    expect(`${name}: the hidden field cannot be seen`, !(await visitor.locator("[name=_website]").isVisible()));
    await visitor.keyboard.press("Tab");
    await visitor.keyboard.type(name);
    await visitor.keyboard.press("Tab");
    await visitor.keyboard.type("ann@example.org");
    await visitor.keyboard.press("Tab");
    await visitor.keyboard.type(`${long} \u00e9\u20ac\u4f60\nsecond line`);
    await visitor.setInputFiles("[name=file]", { name: "r\u00e9sum\u00e9 \u201cone\u201d.txt", mimeType: "text/plain", buffer: Buffer.from("abc") });
    await visitor.keyboard.press("Tab");
    await visitor.keyboard.press("Tab");
    await visitor.keyboard.press("Enter");
    await visitor.waitForURL("**/sent**");
    expect(`${name}: thanks in the language of the visitor`, (await visitor.locator("h1").textContent()) === "Bedankt, je bericht is verstuurd");
    await visitor.reload();
    await owner.goto(`${base}/?q=${encodeURIComponent(name)}`);
    expect(`${name}: one entry that is not suspected`, (await owner.locator(".line").count()) === 1);
    await owner.click(".line");
    const page = await owner.locator(".filled").textContent();
    expect(`${name}: the text arrived`, page.includes("\u00e9\u20ac\u4f60\nsecond line") && page.includes("r\u00e9sum\u00e9 \u201cone\u201d.txt"));
    expect(`${name}: once`, !(await owner.locator(".facts").textContent()).includes("times"));
    await visitor.goto(siteAddress);
    await visitor.fill("#name", name);
    await visitor.fill("#email", "ann@example.org");
    await visitor.fill("#message", "large");
    await visitor.setInputFiles("[name=file]", { name: "large", mimeType: "text/plain", buffer: Buffer.alloc(20 << 20) });
    await visitor.click("button");
    await visitor.waitForURL("**/f/**");
    expect(`${name}: too large is said, and not a broken connection`, (await visitor.locator("h1").textContent()) === "Niet verstuurd, dit is te groot");
    await context.close();
  }
  await browser.close();
}

const form = /action="([^"]+)"/.exec(sitePage)[1];
async function send(fields, headers = {}) {
  const answer = await fetch(form, { method: "POST", redirect: "manual", body: new URLSearchParams(fields),
    headers: { Origin: siteAddress, "User-Agent": "Mozilla/5.0", "Accept-Language": "en", ...headers } });
  await answer.text();
  return answer.status;
}
await send({ name: "Eve", message: "Buy <b>now</b> \u202e https://bit.ly/x", _website: "x" }, { Origin: "https://evil.example" });
await send({ name: "", message: "No name \u0000 here" });

await until("the mail to fail", async () => {
  await owner.goto(`${base}/?state=all`);
  return (await owner.locator("[role=alert]").count()) === 2;
});
await owner.goto(`${base}/?state=suspected`);
const suspect = await owner.locator(".line").first().getAttribute("href");
await owner.goto(`${base}/?q=chromium`);
const entry = await owner.locator(".line").first().getAttribute("href");
await owner.goto(base + entry);
await owner.click("button[value=delete]");
await look(owner, "confirm");
await owner.goto(`${base}/?state=all`);
await owner.check("#pick-all");
expect("all boxes are ticked", (await owner.locator("input[name=uid]:checked").count()) === (await owner.locator("input[name=uid]").count()));
await owner.goto(`${base}/forms/1`);
await owner.click("#secret button");
expect("the secret is shown", (await owner.locator("#secret-text").textContent()).startsWith("whsec_"));
await owner.goto(`${base}/settings`);
await owner.fill("#to", "me@example.org");
await owner.click("form[action='/settings/mail'] button");
expect("a mail server that is down", await owner.locator("#to-error").isVisible());
await look(owner, "mail-error");

const state = await owner.context().storageState();
await first.close();

const pages = {
  entries: "/?state=all",
  nothing: "/?q=nothing",
  entry,
  suspect,
  forms: "/forms",
  form: "/forms/1",
  "new-form": "/forms/new",
  "delete-form": "/forms/1/delete",
  settings: "/settings",
  missing: "/nothing",
};

sitePage = `<form action="${plainForm}" method="post" enctype="multipart/form-data"><input name="name" value="Ann <b>"><textarea name="message">${long}\nmore</textarea>
  <input name="_lang" type="hidden" value="de"><input name="cv" type="file"><button>Send</button></form>`;

for (const engine of ["chromium", "webkit", "firefox"]) {
  const browser = await playwright[engine].launch();
  for (const colorScheme of ["light", "dark"]) {
    for (const width of [320, 390, 1024, 1440]) {
      const context = await browser.newContext({ viewport: { width, height: 900 }, colorScheme, storageState: state });
      const page = await context.newPage();
      for (const [name, path] of Object.entries(pages)) {
        await page.goto(base + path);
        await look(page, `${engine}-${colorScheme}-${width}-${name}`);
      }
      if (width === 1024) {
        await page.goto(`${base}/?state=all`);
        for (let press = 0; press < 12; press++) {
          await page.keyboard.press("Tab");
        }
        expect(`${engine}: the focus can be seen`, await page.evaluate(() => getComputedStyle(document.activeElement).outlineStyle !== "none"));
      }
      await context.close();
      const stranger = await browser.newContext({ viewport: { width, height: 900 }, colorScheme, locale: "de-DE", javaScriptEnabled: true });
      const visitor = await stranger.newPage();
      await visitor.goto(`${base}/`);
      await look(visitor, `${engine}-${colorScheme}-${width}-login`);
      await visitor.goto(`${form}/sent`);
      await look(visitor, `${engine}-${colorScheme}-${width}-thanks`);
      await visitor.goto(siteAddress);
      await visitor.setInputFiles("[name=cv]", { name: "a.txt", mimeType: "text/plain", buffer: Buffer.from("abc") });
      await visitor.click("button");
      await look(visitor, `${engine}-${colorScheme}-${width}-given-back`);
      expect(`${engine}: the text is given back`, (await visitor.locator("textarea").inputValue()) === `${long}\nmore`);
      await visitor.click("button");
      await visitor.waitForURL("**/thanks");
      await stranger.close();
    }
  }
  await browser.close();
}

server.kill("SIGTERM");
site.close();
for (const problem of problems) {
  console.error(problem);
}
console.log(`${problems.length} problems`);
process.exit(problems.length ? 1 : 0);
