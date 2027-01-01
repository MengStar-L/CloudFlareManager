import test from "node:test";
import assert from "node:assert/strict";
import { chromium } from "playwright-core";
import { preview } from "vite";

// A real browser with an isolated profile and intercepted API. No live backend,
// secrets, remote R2 bucket or D1 database is required.
test("production console workflows", { timeout: 90000 }, async (t) => {
  const browser = await chromium.launch({
    ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : { channel: "chrome" }),
    headless: true,
  });
  t.after(() => browser.close());
  const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } });
  t.after(() => { server.httpServer.closeAllConnections(); server.httpServer.close(); });
  const base = `http://127.0.0.1:${server.httpServer.address().port}`;
  const page = await browser.newPage({ reducedMotion: "reduce", viewport: { width: 1440, height: 950 } });
  t.after(() => page.close());
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const assetNames = new Set();
  const account = { id: "a", name: "Sample", health_status: "healthy", enabled: true, capabilities: [{ name: "d1", available: true }] };
  const file = (key) => ({ name: key, key, kind: "file", content_type: "text/plain", size: 1, state: "committed", last_modified: new Date().toISOString() });
  let created, cursor, resolveQuery, resolvePage, deleted = false;
  let resolveUpload, healthChecks = 0, readyChecks = 0;
  const uploadRequests = [], registrations = [];
  let duplicateScans = 0;
  const pausedUpload = new Promise((resolve) => { resolveUpload = resolve; });
  const pausedQuery = new Promise((resolve) => { resolveQuery = resolve; });
  const pausedPage = new Promise((resolve) => { resolvePage = resolve; });
  await page.route("**/*", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== base) return route.abort();
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (path === "/healthz") return route.fulfill({ json: { version: ++healthChecks === 1 ? "v1.0" : "2.0" } });
    if (path === "/readyz") return route.fulfill({ json: { status: ++readyChecks === 1 ? "starting" : "ready" } });
    if (!url.pathname.startsWith("/api/")) {
      assetNames.add(url.pathname);
      return route.continue();
    }
    let json = {};
    if (path === "/files/content") {
      uploadRequests.push([url.searchParams.get("mount_id"), url.searchParams.get("key")]);
      if (uploadRequests.length === 1) return route.fulfill({ status: 507, json: { error: { code: "staging_limit", message: "暂存空间不足" } } });
      await pausedUpload;
    }
    if (path === "/system/update") {
      json = request.method() === "POST" ? { version: "v2.0" } : { current_version: "v1.0", latest_version: "v2.0", update_available: true, asset_name: "test" };
    }
    if (path === "/session") json = { csrf_token: "local" };
    if (path === "/accounts") json = { accounts: [account] };
    if (path === "/ai/usage") json = { accounts: [] };
    if (path === "/jobs") json = { jobs: [] };
    if (path === "/overview") json = { object_count: 501, active_jobs: 19, duplicate_mappings: 2, recent: [file("z-latest")] };
    if (path === "/r2/objects") {
      cursor = url.searchParams.get("after");
      json = cursor ? { objects: [file("second-page")] } : { objects: [file("first-page")], next_marker: "a+b &ä" };
    }
    if (path === "/r2/buckets") json = { buckets: [], account_usage: [] };
    if (path === "/r2/buckets" && request.method() === "POST") {
      registrations.push(request.postDataJSON());
      json = { id: "bucket", scan_job_id: "adopt1" };
    }
    if (path.endsWith("/adopt")) duplicateScans++;
    if (path === "/jobs/adopt1") json = { job: { id: "adopt1", status: "failed", error: "接管任务测试失败" } };
    if (path === "/r2/remote-buckets") json = { buckets: [{ name: "testbucket", jurisdiction: "default", managed: false }] };
    if (path === "/r2/findings") json = { findings: [] };
    if (path === "/credentials" && request.method() === "POST") {
      created = request.postDataJSON();
      json = { ...created, public_id: "id", secret: "test" };
    }
    if (path === "/credentials" && request.method() === "GET") json = { credentials: [] };
    if (path === "/files") {
      const dir = url.searchParams.get("path");
      if (url.searchParams.has("after")) {
        await pausedPage;
        json = { entries: [file("stale-page")] };
      } else {
        json = { mount_name: "Demo", directory_count: 0, file_count: 1, entries: [file(dir === "A/" ? "from-A" : "from-B")], next_marker: dir === "A/" ? "next" : "" };
      }
    }
    if (request.method() === "DELETE") deleted = true;
    if (path === "/d1/databases") json = { databases: [{ uuid: "one", name: "Alpha" }, { uuid: "two", name: "Bravo" }] };
    if (path.endsWith("/query")) {
      if (path.includes("/one/")) await pausedQuery;
      json = { results: [path.includes("/one/") ? "stale-sql" : "new-sql"], warning: "历史记录未保存" };
    }
    return route.fulfill({ json });
  });
  const visible = (name) => page.getByText(name, { exact: true }).first().waitFor();
  page.on("console", (m) => { if (m.type() === "error" && !m.text().includes("507")) console.error(m.text().slice(0, 300)); });
  page.on("pageerror", (err) => console.error(err.message));
  await page.goto(base);
  await visible("501");
  await visible("19");
  await visible("z-latest");
  await page.getByRole("alert").filter({ hasText: "重复物理映射" }).waitFor();
  assert.ok(!Array.from(assetNames).some((name) => name.includes("SQLEditor")));
  console.log("overview counts, duplicate warning, deferred SQL editor OK");

  await page.goto(base + "/#storage");
  await page.getByRole("button", { name: "加载更多对象" }).click();
  await visible("second-page");
  assert.equal(cursor, "a+b &ä");
  assert.equal(await page.getByText("加载更多对象").count(), 0);
  console.log("object pagination OK");
  await page.getByText("物理桶", { exact: true }).first().click();
  await page.getByRole("button", { name: "纳入阵列", exact: true }).click();
  await page.getByText("接管任务测试失败", { exact: true }).first().waitFor();
  assert.deepEqual(registrations, [{ account_id: "a", name: "testbucket", adopted: true }]);
  assert.equal(duplicateScans, 0);
  console.log("single adoption tracked to final job error OK");

  await page.goto(base + "/#access");
  await page.getByText("读写 · 包含移动和删除", { exact: true }).first().click();
  await page.getByRole("option", { name: /只读/ }).click();
  await page.locator("input[name=name]").fill("readonly");
  await page.locator("form.inline-form button[type=submit]").click();
  await visible("访问密钥已创建");
  assert.deepEqual(created.scopes, ["r2:read"]);
  console.log("read-only access scope OK");

  await page.goto(base + "/#files?mount=demo&path=A%2F");
  await visible("from-A");
  const more = page.waitForRequest((r) => r.url().includes("after=next"));
  await page.getByRole("button", { name: "加载更多" }).click();
  await more;
  await page.goto(base + "/#files?mount=demo&path=B%2F");
  await visible("from-B");
  const late = page.waitForResponse((r) => r.url().includes("after=next"));
  resolvePage();
  await late;
  await page.locator("button.file-more").first().click();
  await page.getByText("删除", { exact: true }).last().click();
  await page.getByRole("alertdialog").waitFor();
  await page.keyboard.press("Escape");
  await page.getByRole("alertdialog").waitFor({ state: "hidden" });
  assert.equal(deleted, false);
  assert.equal(await page.getByText("stale-page").count(), 0);
  console.log("stale file page discarded, delete cancelled OK");

  await page.locator('input[type="file"]').setInputFiles({ name: "stay.txt", mimeType: "text/plain", buffer: Buffer.from("test") });
  await page.locator(".upload-error").waitFor();
  const uploading = page.waitForRequest((r) => r.url().includes("/files/content?"));
  await page.getByTitle("重试", { exact: true }).click();
  await uploading;
  await page.goto(base + "/#files?mount=demo&path=A%2F");
  await visible("from-A");
  resolveUpload();
  await page.locator(".upload-success").waitFor();
  assert.deepEqual(uploadRequests, [["demo", "B/stay.txt"], ["demo", "B/stay.txt"]]);
  assert.equal(await page.getByText("from-B").count(), 0);
  console.log("upload retained its original target OK");

  await page.goto(base + "/#d1");
  await visible("Alpha");
  const first = page.waitForRequest((r) => r.url().includes("/one/query"));
  await page.getByRole("button", { name: "执行", exact: true }).click();
  await first;
  await page.getByText("Bravo", { exact: true }).click();
  await page.getByRole("button", { name: "执行", exact: true }).click();
  await page.locator("pre.result-view").filter({ hasText: "new-sql" }).waitFor();
  const old = page.waitForResponse((r) => r.url().includes("/one/query"));
  resolveQuery();
  await old;
  await page.getByText("历史记录未保存", { exact: true }).first().waitFor();
  assert.match(await page.locator("pre.result-view").innerText(), /new-sql/);
  console.log("D1 database switch and history warning OK");

  await page.goto(base + "/#update");
  await page.getByRole("button", { name: "更新并重启" }).click();
  const reload = page.waitForEvent("load", { timeout: 18000 });
  await page.getByRole("button", { name: "开始更新" }).click();
  await reload;
  assert.equal(healthChecks, 3);
  assert.equal(readyChecks, 2);
  assert.deepEqual(errors, []);
  console.log("update waited for both target version and readiness OK");
});
