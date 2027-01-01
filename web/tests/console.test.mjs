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
  let duplicateScans = 0, migrations = 0;
  const backup = { ...account, id: "b", name: "Backup" };
  const sampleBucket = { id: "local", account_id: "a", name: "photos", health_status: "healthy", writable: true };
  const backupBucket = { ...sampleBucket, account_id: "b", id: "other", name: "archive" };
  const usage = { total_bytes: 11200000, free_tier_bytes: 1e10, remaining_bytes: 9988800000 };
  const fedramp = { jurisdiction: "fedramp", http_status: 403, code: 10003, message: "HTTP 403 · cloudflare code 10003: Access Denied" };
  const managed = { name: "photos", jurisdiction: "default", managed: true, bucket_id: "local", health_status: "healthy", payload_bytes: 11200000, object_count: 114 };
  const remoteBuckets = [managed, { name: "testbucket", jurisdiction: "default", managed: false, object_count: 0 }];
  let warnings = [fedramp];
  const recentJobs = [
    { id: "j1", type: "r2.bucket.adopt", progress: 0.25, status: "running" },
    { id: "j2", type: "r2.state.recover", progress: 0, status: "failed", error: "Demo failure" },
  ];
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
    if (path === "/accounts") json = { accounts: [account, backup] };
    if (path === "/ai/usage") json = { accounts: [] };
    if (path === "/jobs") json = { jobs: url.searchParams.has("type") ? [] : recentJobs };
    if (path === "/overview") json = { object_count: 501, active_jobs: 19, duplicate_mappings: 2, recent: [file("z-latest")] };
    if (path === "/r2/objects") {
      cursor = url.searchParams.get("after");
      json = cursor ? { objects: [file("second-page")] } : { objects: [file("first-page"), file(".cf-r2-manager/webdav/demo/A/document.txt")], next_marker: "a+b &ä" };
    }
    if (path === "/r2/buckets") json = { buckets: [sampleBucket, backupBucket], account_usage: [{
      account_id: "a", managed_bytes: usage.total_bytes, reserved_bytes: 0, unmanaged_bytes: 0, usage_incomplete: true,
      class_a_ops: 10, class_b_ops: 130, class_a_soft_limit: 10000, class_b_soft_limit: 20000, account_storage_soft_limit_bytes: 1e10,
    }] };
    if (path === "/r2/buckets" && request.method() === "POST") {
      registrations.push(request.postDataJSON());
      json = { id: "bucket", scan_job_id: "adopt1" };
    }
    if (path.endsWith("/adopt")) duplicateScans++;
    if (path === "/jobs/adopt1") json = { job: { id: "adopt1", status: "failed", error: "接管任务测试失败" } };
    if (path === "/r2/overview") json = { accounts: [
      { account_id: "a", account_name: "Sample", buckets: remoteBuckets, usage, warnings },
      { account_id: "b", account_name: "Backup", buckets: [backupBucket] },
    ] };
    if (path === "/r2/remote-buckets") {
      json = url.searchParams.get("account_id") === "b"
        ? { buckets: [{ ...managed, name: "archive", bucket_id: "other", lifecycle_state: "delete_failed", deletion_error_code: "bucket_not_empty" }] }
        : { buckets: warnings.some((w) => w.jurisdiction === "default") ? [{ ...managed, remote_unknown: true }] : remoteBuckets, usage, warnings };
    }
    if (path === "/r2/rebalance") migrations++;
    if (path === "/r2/buckets/local/orphans/scan" || path === "/jobs/scan1") {
      json = { job: { id: "scan1", type: "r2.bucket.orphans.scan", resource_key: "local", status: path === "/jobs/scan1" ? "succeeded" : "pending" } };
    }
    if (path === "/r2/findings") json = { findings: url.searchParams.get("bucket_id") === "local"
      ? [{ id: "1", kind: "orphan", physical_bucket_id: "local", physical_key: "outside-index.txt", found_at: new Date().toISOString() }]
      : [] };
    if (path === "/credentials" && request.method() === "POST") {
      created = request.postDataJSON();
      json = { ...created, public_id: "id", secret: "test" };
    }
    if (path === "/credentials" && request.method() === "GET") json = { credentials: [] };
    if (path === "/files") {
      const dir = url.searchParams.get("path");
      if (!url.searchParams.has("mount_id")) json = { entries: [] };
      else if (url.searchParams.has("after")) {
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

  await page.getByRole("link", { name: /活动任务/ }).click();
  await visible("接管已有对象");
  assert.equal(await page.getByText("Demo failure").count(), 0);
  await page.getByRole("button", { name: /失败 1/ }).click();
  await visible("Demo failure");
  await page.getByRole("searchbox").fill("j1");
  await page.getByRole("button", { name: "查看全部" }).click();
  await visible("恢复中断操作");
  console.log("overview shortcuts and job filters OK");

  await page.goto(base + "/#storage");
  await page.getByRole("button", { name: "加载更多对象" }).click();
  await visible("second-page");
  assert.equal(cursor, "a+b &ä");
  assert.equal(await page.getByText("加载更多对象").count(), 0);
  await page.getByRole("link", { name: "打开所在文件夹" }).click();
  await visible("from-A");
  await page.goBack();
  await visible("first-page");
  console.log("object pagination, folder link and browser Back OK");
  const objectQuery = page.getByRole("textbox", { name: "对象前缀" });
  const prefix = "folder/a+b ?&中文";
  await objectQuery.fill(prefix);
  const filtered = page.waitForRequest((r) => new URL(r.url()).searchParams.get("prefix") === prefix);
  await objectQuery.press("Enter");
  await filtered;
  await page.reload();
  await visible("first-page");
  assert.equal(await objectQuery.inputValue(), prefix);
  await page.getByRole("button", { name: "清除筛选" }).click();
  await page.waitForURL((url) => !url.hash.includes("prefix="));

  await page.getByRole("tab", { name: "桶概览" }).click();
  const info = page.locator(".region-feedback[role=status]");
  await info.waitFor();
  await page.locator(".usage-details summary").click();
  await visible("仅计已知用量");
  await page.locator(".usage-details summary").click();
  assert.equal(await info.locator("details[open]").count(), 0);
  assert.equal(await page.getByText(/10003/).isVisible(), false);
  await info.locator("summary").click();
  await page.getByText(/10003/).waitFor();
  await page.getByText(/9\.99 GB/).waitFor();
  await page.getByRole("link", { name: "管理存储桶" }).last().click();
  await visible("archive");
  assert.match(page.url(), /account=b/);
  await page.reload();
  await visible("archive");
  await page.getByRole("button", { name: "archive 更多操作" }).click();
  await page.getByRole("menuitem", { name: "重试删除存储桶" }).click();
  assert.ok(await page.locator("input[value=empty_only]").isChecked());
  await page.keyboard.press("Escape");
  await page.getByRole("alertdialog").waitFor({ state: "hidden" });
  await page.getByRole("searchbox").fill("arch");
  await page.locator(".context-bar button").click();
  await page.getByRole("option", { name: "Sample" }).click();
  await visible("testbucket");
  assert.equal(await page.getByRole("searchbox").inputValue(), "");
  assert.equal(await page.getByText("archive", { exact: true }).count(), 0);
  console.log("prefix, optional region, account navigation and safe retry OK");

  await page.getByRole("searchbox").fill("PHOTO");
  assert.equal(await page.getByText("testbucket").count(), 0);
  await page.getByRole("button", { name: /未纳入 1/ }).click();
  await page.getByRole("button", { name: "清除筛选" }).click();
  await visible("testbucket");
  await page.setViewportSize({ width: 375, height: 812 });
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  assert.ok(await page.locator(".bucket-table").evaluate((el) => el.scrollWidth <= el.clientWidth));
  await page.getByRole("button", { name: "photos 更多操作" }).click();
  await page.getByRole("menuitem", { name: "仅移出阵列" }).click();
  await page.getByRole("alertdialog").getByText(/都会保留/).waitFor();
  await page.getByRole("alertdialog").getByText("取消", { exact: true }).click();
  assert.equal(deleted, false);
  await page.setViewportSize({ width: 1440, height: 950 });

  warnings = [{ ...fedramp, http_status: 503 }];
  await page.getByRole("button", { name: "刷新", exact: true }).click();
  const alert = page.locator(".region-feedback[role=alert]");
  await alert.getByText(/FedRAMP查询失败/).waitFor();
  warnings = [fedramp, { ...fedramp, jurisdiction: "default" }];
  await alert.getByRole("button", { name: "重试" }).click();
  await visible("远端状态未确认");
  await page.getByRole("button", { name: "photos 更多操作" }).click();
  assert.equal(await page.getByRole("menuitem", { name: "删除 Cloudflare 存储桶" }).getAttribute("aria-disabled"), "true");
  await page.keyboard.press("Escape");
  warnings = [{ jurisdiction: "fedramp", message: fedramp.message }];
  await alert.getByRole("button", { name: "重试" }).click();
  await info.waitFor();
  console.log("mobile bucket menu, real region errors, unknown identity and legacy response OK");

  await page.getByRole("button", { name: "扫描未收录" }).click();
  await page.getByRole("link", { name: "查看扫描结果" }).click();
  await visible("outside-index.txt");
  await page.getByText("扫描结果 · Sample / photos").waitFor();
  await page.getByRole("link", { name: "查看全部桶" }).click();
  await page.getByText("暂无扫描发现").waitFor();
  assert.equal(await page.getByText("outside-index.txt").count(), 0);
  console.log("automatic scan completion and bucket-specific findings OK");

  await page.goto(base + "/#storage?tab=buckets&account=unavailable");
  await page.getByRole("alert").filter({ hasText: "链接中的账号已不可用" }).waitFor();
  assert.equal(await page.locator(".bucket-table").count(), 0);
  await page.goto(base + "/#storage?tab=maintenance&account=a");
  const selectors = page.locator(".rebalance-form .select-field button");
  await selectors.first().click();
  await page.getByRole("option", { name: "Sample / photos" }).click();
  await selectors.last().click();
  await page.getByRole("option", { name: "Backup / archive" }).click();
  await page.getByRole("button", { name: "迁移对象" }).click();
  await page.getByRole("alertdialog").getByText(/全部对象/).waitFor();
  await page.getByRole("alertdialog").getByText("取消", { exact: true }).click();
  assert.equal(migrations, 0);
  await page.getByText("物理桶", { exact: true }).first().click();
  await page.getByRole("button", { name: "纳入阵列", exact: true }).click();
  await page.getByText("接管任务测试失败", { exact: true }).first().waitFor();
  assert.deepEqual(registrations, [{ account_id: "a", name: "testbucket", adopted: true }]);
  assert.equal(duplicateScans, 0);
  console.log("single adoption tracked to final job error OK");

  await page.goto(base + "/#files");
  await page.getByRole("link", { name: "创建 WebDAV 密钥" }).click();
  await page.getByText("WebDAV", { exact: true }).first().waitFor();
  await page.getByText("读写 · 包含移动和删除", { exact: true }).first().click();
  await page.getByRole("option", { name: /只读/ }).click();
  await page.locator("input[name=name]").fill("readonly");
  await page.locator("form.inline-form button[type=submit]").click();
  await visible("访问密钥已创建");
  assert.deepEqual(created.scopes, ["r2:read"]);
  assert.equal(created.kind, "webdav");
  await page.evaluate(() => Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true }));
  await page.getByTitle("复制密钥").click();
  await visible("无法访问剪贴板，请选中文本手动复制。");
  assert.equal(await page.getByText("密钥已复制").count(), 0);
  console.log("read-only access scope OK");

  await page.goto(base + "/#files?mount=demo&path=A%2F");
  await visible("from-A");
  await page.getByRole("searchbox", { name: "筛选已加载的项目" }).fill("missing");
  await visible("已加载的项目中没有匹配项");
  await page.getByRole("button", { name: "清除筛选" }).click();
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
