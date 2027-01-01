import { FormEvent, useEffect, useLayoutEffect, useRef, useState } from "react";
import { ArrowRight, ArrowRightLeft, Boxes, ChevronDown, Copy, File, FolderInput, Gauge, Plus, RefreshCw, RotateCcw, ScanSearch, Search, Trash2, Unlink, Wrench } from "lucide-react";
import { Button, Menu, MenuItem, MenuTrigger, Popover } from "react-aria-components";
import { BucketListWarnings, regionName, type JurisdictionWarning } from "../components/BucketListWarnings";
import { ListTools } from "../components/ListTools";
import { findingsLink, jobLabel, storageLink, usePageParams } from "../navigation";
import { api } from "../api";
import type {
  Account,
  BackgroundJob,
  Bucket,
  BucketDeleteConfirmation,
  BucketDeletionJobPayload,
  R2AccountUsage,
  R2Object,
  RemoteBucketView,
} from "../types";
import { Empty, ErrorBanner, NoAccountHint, PageHeader, RefreshButton, Segmented, Status, formatBytes } from "../components/UI";
import { BucketDeleteDialog } from "../components/BucketDeleteDialog";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { Reveal } from "../components/Motion";
import { SelectField } from "../components/SelectField";
import { TableSkeleton } from "../components/Skeleton";
import { useCopyText, useToast } from "../components/Toast";

interface RemoteUsageSummary {
  free_tier_bytes: number;
  total_bytes?: number;
  remaining_bytes?: number;
  usage_error?: string;
}

interface AccountBucketsView {
  account_id: string;
  account_name: string;
  buckets?: RemoteBucketView[] | null;
  usage?: RemoteUsageSummary;
  error?: string;
  warnings?: JurisdictionWarning[];
}

interface RemoteDeleteTarget {
  view: RemoteBucketView;
  accountID: string;
  accountName?: string;
}

const bucketDeletionStageLabels: Record<string, string> = {
  queued: "等待执行",
  fenced: "隔离本地访问",
  settled: "本地写入已收敛",
  clearing: "清空桶内文件",
  deleting_bucket: "删除存储桶",
  validate_identity: "验证桶身份",
  fence_local: "隔离本地访问",
  settle_local: "等待写入结束",
  clear_objects: "清空桶内文件",
  abort_multipart: "终止分片上传",
  delete_bucket: "删除存储桶",
  finalize_local: "清理本地登记",
};

const bucketDeletionErrorLabels: Record<string, string> = {
  bucket_not_empty: "桶内仍有文件。请先删除桶内所有文件，或重试并选择“一键清空并删除桶”。",
  bucket_busy: "桶仍有写入或分片任务正在收尾，请稍后重试。",
  bucket_deleting: "该桶已有删除任务正在运行。",
  bucket_locked: "该桶受 Cloudflare Bucket Lock 或保留策略保护，请先在 Cloudflare 中解除后再重试。",
  permission_denied: "Cloudflare API Token 没有删除该桶所需的权限。",
  s3_credentials_required: "桶内存在未完成的分片上传，请先配置 R2 S3 访问密钥。",
  external_writes_detected: "清空期间检测到新的写入，请停止其他程序写入后重试。",
  bucket_identity_changed: "检测到同名桶已经变化，为避免误删，任务已停止。",
  bucket_identity_unverifiable: "无法核验远端桶身份，为避免误删，任务已停止。",
  unsupported_jurisdiction: "当前版本仅支持删除默认管辖区的桶。",
  partial_delete_failed: "部分文件删除失败。未成功删除的文件仍保留在桶内，请检查权限后重试。",
  rate_limited: "Cloudflare 请求多次受限，自动重试已停止，请稍后手动重试。",
  cloudflare_unavailable: "Cloudflare 多次不可用，自动重试已停止，请稍后手动重试。",
  local_finalize_failed: "远端桶已处理，但本地登记清理失败，请重试。",
};

function deletionPayload(job?: BackgroundJob): BucketDeletionJobPayload {
  if (!job?.payload) return {};
  if (typeof job.payload === "string") {
    try { return JSON.parse(job.payload) as BucketDeletionJobPayload; }
    catch { return {}; }
  }
  return job.payload as BucketDeletionJobPayload;
}

function creationIdentity(value?: string) {
  if (!value) return "";
  const match = value.trim().match(/^(.+:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/i);
  if (!match) return "";
  const wholeSecond = Date.parse(`${match[1]}${match[3]}`);
  if (!Number.isFinite(wholeSecond)) return "";
  return `${wholeSecond}:${(match[2] ?? "").padEnd(9, "0")}`;
}

function sameDeletionIdentity(job: BackgroundJob, view: RemoteBucketView) {
  if (view.remote_missing) return true;
  const expected = creationIdentity(deletionPayload(job).expected_creation_date);
  const current = creationIdentity(view.creation_date);
  return expected !== "" && current !== "" && expected === current;
}

function overviewBucketStatus(view: RemoteBucketView) {
  if (view.remote_unknown) return <Status value="warning" label="远端状态未确认" />;
  if (view.lifecycle_state === "deleting" || view.deletion_status === "pending" || view.deletion_status === "running") {
    return <Status value="running" label="正在删除" />;
  }
  if (view.lifecycle_state === "delete_failed" || view.deletion_status === "failed") {
    const detail = bucketDeletionErrorLabels[view.deletion_error_code ?? ""] || view.deletion_error;
    return <div className="bucket-job-state"><Status value="error" label="删除失败" />{detail && <small className="danger-text">{detail}</small>}</div>;
  }
  if (view.remote_missing) return <Status value="error" label="远端已不存在" />;
  if (view.managed) return <Status value={view.health_status || "unknown"} label={view.health_status === "healthy" ? "阵列中" : view.health_status === "error" ? "S3 访问异常" : "待验证"} />;
  return <Status value="unmanaged" label="未纳入" />;
}

function ObjectKey({ value }: { value: string }) {
  const copy = useCopyText();
  const mount = /^\.cf-r2-manager\/webdav\/([^/]+)\/(.*)$/s.exec(value);
  const folder = mount && new URLSearchParams({ mount: mount[1], path: mount[2].slice(0, mount[2].lastIndexOf("/") + 1) });
  return <div className="object-key">
    <span>{value}{folder && <small><a className="text-link" href={`#files?${folder}`}>打开所在文件夹 <ArrowRight size={13} /></a></small>}</span>
    <button type="button" className="icon-button" aria-label="复制对象键" title="复制对象键" onClick={() => void copy(value, "对象键已复制")}><Copy size={14} /></button>
  </div>;
}

export function StoragePage() {
  const params = usePageParams();
  const viewParam = params.get("tab");
  const tab = viewParam === "overview" || viewParam === "buckets" || viewParam === "maintenance" ? viewParam : "objects";
  const appliedPrefix = params.get("prefix") ?? "";
  const findingBucket = tab === "maintenance" ? params.get("bucket") ?? "" : "";
  const [scanned, setScanned] = useState<string[]>([]);
  const objectEpoch = useRef(0);
  const [cursor, setCursor] = useState({ filter: "", after: "" });
  const [paging, setPaging] = useState(false);
  const [objects, setObjects] = useState<R2Object[]>([]);
  const [buckets, setBuckets] = useState<Bucket[]>([]);
  const [accounts, setAccounts] = useState<Account[]>([]);
  const [accountUsage, setAccountUsage] = useState<R2AccountUsage[]>([]);
  const [prefix, setPrefix] = useState("");
  const [findings, setFindings] = useState<Array<{ id: string; physical_bucket_id: string; physical_key: string; kind: string; detail?: string; found_at: string }>>([]);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const selectedID = params.get("account");
  const bucketAccountID = selectedID ? accounts.find((account) => account.id === selectedID)?.id ?? "" : accounts[0]?.id ?? "";
  const currentAccount = useRef(bucketAccountID);
  const [bucketQuery, setBucketQuery] = useState("");
  const [bucketFilter, setBucketFilter] = useState("all");
  const [creating, setCreating] = useState(false);
  const [move, setMove] = useState<{ source: Bucket; target: Bucket; prefix: string } | null>(null);
  const setTab = (next: string) => { window.location.hash = storageLink(next, bucketAccountID, appliedPrefix); };
  const [remoteList, setRemoteList] = useState<RemoteBucketView[]>([]);
  const [usageSummary, setUsageSummary] = useState<RemoteUsageSummary | null>(null);
  const [remoteError, setRemoteError] = useState("");
  const [remoteWarnings, setRemoteWarnings] = useState<JurisdictionWarning[]>([]);
  const [remoteLoading, setRemoteLoading] = useState(false);
  const [newBucketName, setNewBucketName] = useState("");
  const remoteEpoch = useRef(0);
  const [overview, setOverview] = useState<AccountBucketsView[] | null>(null);
  const [overviewLoading, setOverviewLoading] = useState(false);
  const overviewEpoch = useRef(0);
  const overviewFetchedAt = useRef(0);
  const [sourceBucketID, setSourceBucketID] = useState("");
  const [targetBucketID, setTargetBucketID] = useState("");
  const [unlinkTarget, setUnlinkTarget] = useState<Bucket | null>(null);
  const [remoteDeleteTarget, setRemoteDeleteTarget] = useState<RemoteDeleteTarget | null>(null);
  const [jobIDs, setJobIDs] = useState<string[]>([]);
  const [deletionJobs, setDeletionJobs] = useState<BackgroundJob[]>([]);
  const deletionEpoch = useRef(0);
  const deletionPolling = useRef(false);
  const toast = useToast();

  async function loadMoreObjects() {
    if (paging || !cursor.after || loading) return;
    const request = objectEpoch.current;
    setPaging(true);
    const query = new URLSearchParams({ limit: "500", prefix: cursor.filter, after: cursor.after });
    try {
      const data = await api.get<{ objects: R2Object[]; next_marker?: string }>(`/api/v1/r2/objects?${query}`);
      if (request !== objectEpoch.current) return;
      setObjects((current) => [...current, ...(data.objects ?? [])]);
      setCursor({ filter: cursor.filter, after: data.next_marker ?? "" });
    } catch (reason) {
      if (request === objectEpoch.current) setError((reason as Error).message);
    } finally {
      if (request === objectEpoch.current) setPaging(false);
    }
  }

  // Refresh the currently visible tab even if a mutation finished after navigation.
  const activeView = useRef({ tab: String(tab), filter: appliedPrefix, findingBucket });
  async function load() {
    const { tab: view, filter, findingBucket: bucket } = activeView.current;
    const findingQuery = new URLSearchParams({ limit: "500" });
    if (bucket) findingQuery.set("bucket_id", bucket);
    const request = ++objectEpoch.current;
    setPaging(false);
    setCursor({ filter, after: "" });
    try {
      const [objectData, bucketData, accountData, findingData] = await Promise.all([
        view === "objects" ? api.get<{ objects: R2Object[]; next_marker?: string }>(`/api/v1/r2/objects?limit=500&prefix=${encodeURIComponent(filter)}`) : null,
        api.get<{ buckets: Bucket[]; account_usage: R2AccountUsage[] }>("/api/v1/r2/buckets"),
        api.get<{ accounts: Account[] }>("/api/v1/accounts"),
        view === "maintenance" ? api.get<{ findings: typeof findings }>(`/api/v1/r2/findings?${findingQuery}`) : null,
      ]);
      if (request !== objectEpoch.current) return;
      if (objectData) {
        setCursor({ filter, after: objectData.next_marker ?? "" });
        setObjects(objectData.objects ?? []);
      }
      if (findingData) setFindings(findingData.findings ?? []);
      const nextAccounts = accountData.accounts ?? [];
      const nextBuckets = bucketData.buckets ?? [];
      setBuckets(nextBuckets);
      setAccountUsage(bucketData.account_usage ?? []);
      setAccounts(nextAccounts);
      setSourceBucketID((current) => nextBuckets.some((item) => item.id === current) ? current : "");
      setTargetBucketID((current) => nextBuckets.some((item) => item.id === current) ? current : "");
    } catch (reason) { if (request === objectEpoch.current) setError((reason as Error).message); }
    finally { if (request === objectEpoch.current) setLoading(false); }
  }
  useLayoutEffect(() => {
    activeView.current = { tab, filter: appliedPrefix, findingBucket };
    setError("");
    setMove(null);
    setUnlinkTarget(null);
    setRemoteDeleteTarget(null);
    setPrefix(appliedPrefix);
    if (tab === "objects") { setLoading(true); setObjects([]); }
    if (tab === "maintenance") { setLoading(true); setFindings([]); }
    void load();
  }, [appliedPrefix, tab, findingBucket]);

  // 选中账号后从 Cloudflare 拉取全部真实存在的桶（含用量与阵列状态）。
  async function loadRemote(id = bucketAccountID) {
    if (id !== currentAccount.current) return;
    const epoch = ++remoteEpoch.current;
    setRemoteWarnings([]);
    if (!id) { setRemoteList([]); setUsageSummary(null); setRemoteError(""); setRemoteLoading(false); return; }
    setRemoteLoading(true);
    setRemoteError("");
    try {
      const data = await api.get<{ buckets: RemoteBucketView[] | null; usage: RemoteUsageSummary; warnings?: JurisdictionWarning[] }>(`/api/v1/r2/remote-buckets?account_id=${encodeURIComponent(id)}`);
      if (epoch !== remoteEpoch.current) return;
      const views = data.buckets ?? [];
      setRemoteList(views);
      setUsageSummary(data.usage ?? null);
      setRemoteWarnings(data.warnings ?? []);
      const known = new Set(deletionJobs.map((job) => job.id));
      const missingIDs = [...new Set(views.map((view) => view.deletion_job_id).filter(
        (jobID): jobID is string => typeof jobID === "string" && jobID !== "" && !known.has(jobID),
      ))];
      if (missingIDs.length > 0) {
        const responses = await Promise.allSettled(missingIDs.map((jobID) => api.get<{ job: BackgroundJob }>(`/api/v1/jobs/${jobID}`)));
        if (epoch !== remoteEpoch.current) return;
        const recovered = responses.flatMap((result) => result.status === "fulfilled" ? [result.value.job] : []);
        if (recovered.length > 0) {
          setDeletionJobs((current) => {
            const recoveredIDs = new Set(recovered.map((job) => job.id));
            return [...current.filter((job) => !recoveredIDs.has(job.id)), ...recovered];
          });
        }
      }
    } catch (reason) {
      if (epoch === remoteEpoch.current) { setRemoteList([]); setUsageSummary(null); setRemoteError((reason as Error).message); }
    } finally {
      if (epoch === remoteEpoch.current) setRemoteLoading(false);
    }
  }
  async function loadDeletionJobs(id = bucketAccountID) {
    if (id !== currentAccount.current) return;
    if (!id) { setDeletionJobs([]); return; }
    const epoch = ++deletionEpoch.current;
    const path = `/api/v1/jobs?limit=200&type=r2.bucket.delete-remote&resource_key_prefix=${encodeURIComponent(`${id}/`)}`;
    try {
      const data = await api.get<{ jobs: BackgroundJob[] }>(path);
      if (epoch === deletionEpoch.current) {
        const listed = data.jobs ?? [];
        setDeletionJobs((current) => {
          const listedIDs = new Set(listed.map((job) => job.id));
          const retained = current.filter((job) => job.resource_key?.startsWith(`${id}/`) && !listedIDs.has(job.id));
          return [...listed, ...retained];
        });
      }
    } catch (reason) {
      if (epoch === deletionEpoch.current) setError((reason as Error).message);
    }
  }

  function clearBucketFilters() {
    setBucketQuery("");
    setBucketFilter("all");
  }

  useLayoutEffect(() => {
    currentAccount.current = bucketAccountID;
    ++remoteEpoch.current;
    ++deletionEpoch.current;
    deletionPolling.current = false;
    setDeletionJobs([]);
    setRemoteList([]);
    setUsageSummary(null);
    setRemoteError("");
    setRemoteWarnings([]);
    setRemoteDeleteTarget(null);
    setUnlinkTarget(null);
    setError("");
    clearBucketFilters();
    setCreating(false);
    setNewBucketName("");
  }, [bucketAccountID]);

  useEffect(() => {
    if (tab === "buckets") void Promise.all([loadRemote(bucketAccountID), loadDeletionJobs(bucketAccountID)]);
  }, [bucketAccountID, tab]);

  const hasActiveDeletionJobs = deletionJobs.some((job) => job.status === "pending" || job.status === "running");
  useEffect(() => {
    if (!hasActiveDeletionJobs) {
      if (deletionPolling.current) {
        deletionPolling.current = false;
        if (tab === "overview") {
          void Promise.all([loadRemote(bucketAccountID), load(), loadOverview()]);
        } else {
          setOverview(null);
          void Promise.all([loadRemote(bucketAccountID), load()]);
        }
      }
      return;
    }
    deletionPolling.current = true;
    let cancelled = false;
    let timer = window.setTimeout(async function poll() {
      await loadDeletionJobs(bucketAccountID);
      if (!cancelled) timer = window.setTimeout(poll, 2000);
    }, 2000);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [bucketAccountID, hasActiveDeletionJobs, tab]);

  // 跨账号桶概览：进入页签时按需加载；相关操作后置空以便下次重新拉取。
  async function loadOverview() {
    const epoch = ++overviewEpoch.current;
    setOverviewLoading(true);
    try {
      const data = await api.get<{ accounts: AccountBucketsView[] | null }>("/api/v1/r2/overview");
      if (epoch === overviewEpoch.current) {
        overviewFetchedAt.current = Date.now();
        setOverview(data.accounts ?? []);
      }
    } catch (reason) { if (epoch === overviewEpoch.current) setError((reason as Error).message); }
    finally { if (epoch === overviewEpoch.current) setOverviewLoading(false); }
  }
  useEffect(() => { if (tab === "overview" && (overview === null || Date.now() - overviewFetchedAt.current > 30_000)) void loadOverview(); }, [tab, overview]);

  // 在同一页面内跟踪扫描、索引和迁移任务。
  function trackJob(id?: string) {
    if (id) setJobIDs((current) => current.includes(id) ? current : [...current, id]);
  }

  useEffect(() => {
    if (!jobIDs.length) return;
    let cancelled = false;
    let timer = window.setTimeout(async function poll() {
      const resolved = await Promise.allSettled(jobIDs.map((id) => api.get<{ job: BackgroundJob }>(`/api/v1/jobs/${id}`)));
      if (cancelled) return;
      const done = new Set<string>();
      for (const [index, response] of resolved.entries()) {
        if (response.status === "rejected") {
          if (response.reason?.status === 404) {
            done.add(jobIDs[index]);
            setError("找不到该任务，请在任务页核对执行结果。");
          }
          continue;
        }
        const job = response.value.job;
        if (job.status === "failed") setError(job.error || "任务失败，请在任务页查看详情。");
        if (job.status === "succeeded") {
          toast.show(`${jobLabel(job.type) || "后台任务"}已完成`);
          const id = job.resource_key;
          if (job.type === "r2.bucket.orphans.scan" && id) {
            setScanned((items) => items.includes(id) ? items : [...items, id]);
          }
        }
        if (job.status === "succeeded" || job.status === "failed") done.add(job.id);
      }
      if (done.size) {
        setJobIDs((items) => items.filter((id) => !done.has(id)));
        void load();
        if (tab === "overview") void loadOverview();
        else setOverview(null);
        if (tab === "buckets") void loadRemote();
      } else timer = window.setTimeout(poll, 2000);
    }, 1500);
    return () => { cancelled = true; window.clearTimeout(timer); };
  }, [jobIDs, tab, bucketAccountID, appliedPrefix]);

  async function addBucket(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const formElement = event.currentTarget;
    const form = new FormData(formElement);
    const name = String(form.get("name") ?? "");
    if (busy || !name) return;
    setBusy(true);
    setError("");
    try {
      const result = await api.post<{ scan_job_id?: string }>("/api/v1/r2/buckets", { account_id: bucketAccountID, name, adopted: form.get("adopted") === "on" });
      trackJob(result.scan_job_id);
      setOverview(null);
      formElement.reset(); toast.show(form.get("adopted") === "on" ? "物理桶已登记，接管任务已创建" : "物理桶已登记"); await load();
    } catch (reason) { setError((reason as Error).message); }
    finally { setBusy(false); }
  }

  async function createRemoteBucket(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const name = newBucketName.trim();
    if (busy || !bucketAccountID || !name) return;
    setBusy(true);
    setError("");
    try {
      await api.post("/api/v1/r2/remote-buckets", { account_id: bucketAccountID, name });
      if (currentAccount.current === bucketAccountID) {
        setNewBucketName("");
        setCreating(false);
        clearBucketFilters();
      }
      setOverview(null);
      toast.show(`存储桶 ${name} 已创建`);
      await loadRemote();
    } catch (reason) { setError((reason as Error).message); }
    finally { setBusy(false); }
  }

  // 纳入阵列：本地登记 + 自动触发接管扫描，让已有对象进入索引。
  async function enroll(view: RemoteBucketView) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      const result = await api.post<{ scan_job_id?: string }>("/api/v1/r2/buckets", { account_id: bucketAccountID, name: view.name, adopted: true });
      trackJob(result.scan_job_id);
      setOverview(null);
      toast.show(`${view.name} 已纳入阵列${result.scan_job_id ? "，正在扫描已有对象" : ""}`);
      await Promise.all([load(), loadRemote()]);
    } catch (reason) { setError((reason as Error).message); }
    finally { setBusy(false); }
  }

  async function unlinkBucket(bucket: Bucket) {
    try { await api.delete(`/api/v1/r2/buckets/${bucket.id}`); setOverview(null); toast.show("已移出阵列（Cloudflare 中的桶与对象不受影响）"); await Promise.all([load(), loadRemote()]); }
    catch (reason) { setError((reason as Error).message); throw reason; }
  }

  function openRemoteDeletion(view: RemoteBucketView) {
    setRemoteDeleteTarget({
      view,
      accountID: bucketAccountID,
      accountName: accounts.find((account) => account.id === bucketAccountID)?.name,
    });
  }

  async function deleteRemoteBucket(confirmation: BucketDeleteConfirmation) {
    if (!remoteDeleteTarget) return;
    const target = remoteDeleteTarget;
    const data = await api.post<{ job: BackgroundJob; created: boolean }>(
      `/api/v1/r2/remote-buckets/${encodeURIComponent(target.view.name)}/deletions`,
      {
        account_id: target.accountID,
        jurisdiction: target.view.jurisdiction || "default",
        mode: confirmation.mode,
        confirmation_name: confirmation.confirmationName,
        admin_password: confirmation.adminPassword,
      },
    );
    if (currentAccount.current === target.accountID) {
      setDeletionJobs((current) => [data.job, ...current.filter((job) => job.id !== data.job.id)]);
    }
    setOverview(null);
    toast.show(data.created ? `已创建删除任务：${target.view.name}` : `该桶已有删除任务：${target.view.name}`, "info");
    if (target.accountID === currentAccount.current) {
      void Promise.all([loadRemote(target.accountID), loadDeletionJobs(target.accountID)]);
    }
  }

  function findDeletionCandidate(view: RemoteBucketView) {
    const key = `${bucketAccountID}/${view.jurisdiction || "default"}/${view.name}`;
    const candidates = deletionJobs.filter((job) => job.status !== "succeeded" && (job.resource_key === key || job.id === view.deletion_job_id));
    return candidates.find((job) => job.status === "pending" || job.status === "running") ??
      candidates.find((job) => job.id === view.deletion_job_id) ?? candidates[0];
  }

  function findDeletionJob(view: RemoteBucketView) {
    const candidate = findDeletionCandidate(view);
    return candidate && sameDeletionIdentity(candidate, view) ? candidate : undefined;
  }

  function deletionIdentityIssue(view: RemoteBucketView) {
    if (view.remote_unknown) return "该管辖区查询失败，无法核验远端桶身份，请刷新成功后再删除。";
    if (view.remote_missing) return "";
    const candidate = findDeletionCandidate(view);
    if (!candidate) {
      return (view.lifecycle_state === "delete_failed" ||
        (view.lifecycle_state === "deleting" && view.deletion_status === "failed")) && view.deletion_job_id
        ? "无法核验原删除任务与当前存储桶是否为同一个桶，已禁用重试。"
        : "";
    }
    if (sameDeletionIdentity(candidate, view)) return "";
    const identityRequired = candidate.status === "pending" || candidate.status === "running" ||
      view.lifecycle_state === "delete_failed" || candidate.id === view.deletion_job_id;
    if (!identityRequired && creationIdentity(deletionPayload(candidate).expected_creation_date) && creationIdentity(view.creation_date)) {
      return "";
    }
    return creationIdentity(deletionPayload(candidate).expected_creation_date) && creationIdentity(view.creation_date)
      ? "检测到同名存储桶已重新创建，旧删除任务不会用于当前存储桶。"
      : "无法核验原删除任务与当前存储桶是否为同一个桶，已禁用重试。";
  }

  function renderRemoteBucketStatus(view: RemoteBucketView) {
    if (view.remote_unknown) return <Status value="warning" label="远端状态未确认" />;
    const identityIssue = deletionIdentityIssue(view);
    if (identityIssue) {
      return <div className="bucket-job-state"><Status value="error" label="桶身份已变化" /><small className="danger-text">{identityIssue}</small></div>;
    }
    const job = findDeletionJob(view);
    if (job?.status === "pending" || job?.status === "running") {
      const payload = deletionPayload(job);
      const stage = bucketDeletionStageLabels[payload.stage ?? ""] ?? "执行删除";
      return <div className="bucket-job-state"><Status value={job.status} label={`${stage} ${Math.round(job.progress * 100)}%`} /><small>已删 {payload.deleted_objects ?? 0} 个文件，已终止 {payload.aborted_multipart ?? 0} 个分片</small></div>;
    }
    if (job?.status === "failed" || view.deletion_status === "failed" || view.lifecycle_state === "delete_failed") {
      const code = job?.error_code || view.deletion_error_code || "";
      const detail = bucketDeletionErrorLabels[code] || job?.error || view.deletion_error || "删除失败，请检查任务详情后重试。";
      return <div className="bucket-job-state"><Status value="error" label="删除失败" /><small className="danger-text">{detail}</small></div>;
    }
    if (view.lifecycle_state === "deleting") {
      return <Status value="running" label="正在删除" />;
    }
    if (view.remote_missing) return <Status value="error" label="远端已不存在" />;
    if (view.managed) return <Status value={view.health_status || "unknown"} label={view.health_status === "healthy" ? "阵列中" : view.health_status === "error" ? "S3 访问异常" : "待验证"} />;
    return <Status value="unmanaged" label="未纳入" />;
  }

  async function submitJob(path: string, body: unknown = {}) {
    const data = await api.post<{ job: BackgroundJob }>(path, body);
    if (data.job.type === "r2.bucket.orphans.scan") {
      setScanned((items) => items.filter((id) => id !== data.job.resource_key));
    }
    trackJob(data.job.id);
    toast.show("任务已提交，完成后自动刷新", "info");
  }

  async function schedule(path: string) {
    if (busy) return;
    setBusy(true);
    setError("");
    try { await submitJob(path); }
    catch (reason) { setError((reason as Error).message); }
    finally { setBusy(false); }
  }

  const localBuckets = buckets.filter((bucket) => bucket.account_id === bucketAccountID);
  const movableBuckets = buckets.filter((bucket) => !bucket.lifecycle_state || bucket.lifecycle_state === "active");
  const writableBuckets = movableBuckets.filter((bucket) => bucket.writable && bucket.health_status === "healthy");
  const sourceOptions = writableBuckets.length > 1 ? movableBuckets :
    writableBuckets.length ? movableBuckets.filter((bucket) => bucket.id !== writableBuckets[0].id) : [];
  const targetOptions = writableBuckets.filter((bucket) => bucket.id !== sourceBucketID);
  const canMove = sourceOptions.some((bucket) => bucket.id === sourceBucketID) && targetOptions.some((bucket) => bucket.id === targetBucketID);
  const bucketLabel = (bucket: Bucket) => `${accounts.find((item) => item.id === bucket.account_id)?.name ?? bucket.account_id} / ${bucket.name}`;
  const scanTarget = buckets.find((item) => item.id === findingBucket);
  const managedCount = remoteList.filter((item) => item.managed).length;
  const visibleBuckets = remoteList.filter((item) =>
    (bucketFilter === "all" || Boolean(item.managed) === (bucketFilter === "managed")) &&
    item.name.toLowerCase().includes(bucketQuery.trim().toLowerCase())
  ).sort((a, b) => Number(b.managed) - Number(a.managed) || a.name.localeCompare(b.name));

  function rebalance(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const source = sourceOptions.find((bucket) => bucket.id === sourceBucketID);
    const target = targetOptions.find((bucket) => bucket.id === targetBucketID);
    if (busy || !source || !target || source.id === target.id) return;
    setMove({ source, target, prefix: String(new FormData(event.currentTarget).get("prefix") ?? "") });
  }

  function searchObjects(next: string) {
    if (next === appliedPrefix) { setPrefix(next); setError(""); void load(); }
    else window.location.hash = storageLink("objects", bucketAccountID, next);
  }

  return (
    <>
      <PageHeader
        title="R2 统一存储"
        actions={<RefreshButton onRefresh={() => { setError(""); return Promise.all([
          load(),
          tab === "overview" ? loadOverview() : tab === "buckets" ? loadRemote() : Promise.resolve(),
          tab === "buckets" ? loadDeletionJobs() : Promise.resolve(),
        ]); }} />}
        tabs={<Segmented
          label="存储视图"
          value={tab}
          onChange={setTab}
          items={[
            { id: "objects", label: "对象", icon: <File size={15} /> },
            { id: "overview", label: "桶概览", icon: <Gauge size={15} /> },
            { id: "buckets", label: "物理桶", icon: <Boxes size={15} /> },
            { id: "maintenance", label: "维护", icon: <Wrench size={15} /> },
          ]}
        />}
      />
      {error && <ErrorBanner message={error} onClose={() => setError("")} />}
      {jobIDs.length > 0 && <div role="status" className="notice">正在执行 {jobIDs.length} 项后台任务，完成后自动刷新。 <a className="text-link" href="#activity">查看任务</a></div>}
      {tab === "overview" && accountUsage.length > 0 && <details className="panel usage-details">
        <summary>账号容量与操作额度 {accountUsage.some((item) => item.usage_incomplete) && <span className="field-hint">部分用量尚未核对完整</span>}<ChevronDown size={15} /></summary>
        <p className="field-hint">容量包含预留空间，缺少采样时保留上次记录。操作次数为本程序的本月统计，账单以 Cloudflare 为准。</p>
        <div className="table-wrap"><table>
          <thead><tr><th>账号</th><th>纳管 / 未纳管</th><th>预留</th><th>估算总量</th><th>账号上限</th><th>Class A（月）</th><th>Class B（月）</th></tr></thead>
          <tbody>{accountUsage.map((usage) => <tr key={usage.account_id}>
            <td>{accounts.find((account) => account.id === usage.account_id)?.name ?? usage.account_id}</td>
            <td>{formatBytes(usage.managed_bytes)} / {usage.usage_incomplete && !usage.unmanaged_bytes && (!usage.usage_checked_at || usage.usage_checked_at.startsWith("0001")) ? "未知" : formatBytes(usage.unmanaged_bytes)}
              <small>{usage.usage_incomplete && "样本不完整 · "}{usage.usage_checked_at && !usage.usage_checked_at.startsWith("0001") ? "上次完整核对 " + new Date(usage.usage_checked_at).toLocaleString() : "尚未完整核对"}</small></td>
            <td>{formatBytes(usage.reserved_bytes)}</td>
            <td>{formatBytes(usage.managed_bytes + usage.unmanaged_bytes + usage.reserved_bytes)}{usage.usage_incomplete && <small>仅计已知用量</small>}</td>
            <td>{formatBytes(usage.account_storage_soft_limit_bytes)}</td>
            <td>{usage.class_a_ops.toLocaleString()} / {usage.class_a_soft_limit.toLocaleString()}</td>
            <td>{usage.class_b_ops.toLocaleString()} / {usage.class_b_soft_limit.toLocaleString()}</td>
          </tr>)}</tbody>
        </table></div>
      </details>}
      <Reveal key={tab}>{tab === "objects" ? <>
        <form className="object-search" onSubmit={(event) => { event.preventDefault(); searchObjects(prefix); }}>
          <input aria-label="对象前缀" placeholder="输入对象键的开头，例如 photos/" value={prefix} onChange={(event) => setPrefix(event.target.value)} />
          <button className="primary" type="submit"><Search size={16} />筛选</button>
          {(appliedPrefix || prefix) && <button type="button" className="text-link" onClick={() => searchObjects("")}>清除筛选</button>}
        </form>
        <section className="panel">{loading ? <TableSkeleton columns={5} /> : objects.length === 0 ?
          <Empty>{appliedPrefix ? <>没有匹配此前缀的对象 <button className="text-link" onClick={() => searchObjects("")}>查看全部</button></> :
            <>暂无索引对象 <a className="text-link" href={storageLink("buckets", bucketAccountID)}>去管理存储桶</a></>}</Empty>
          : <div className="table-wrap"><table>
          <thead><tr><th>对象键</th><th>大小</th><th>类型</th><th>状态</th><th>更新时间</th></tr></thead>
          <tbody>{objects.map((object) => <tr key={object.key}><td className="mono"><ObjectKey value={object.key} /></td><td>{formatBytes(object.size)}</td><td>{object.content_type || "-"}</td><td><Status value={object.state} /></td><td>{new Date(object.last_modified).toLocaleString()}</td></tr>)}</tbody>
        </table></div>}</section>
        {cursor.after && <div className="pagination"><span>已显示 {objects.length} 个对象</span>
          <button type="button" disabled={paging} onClick={() => void loadMoreObjects()}>{paging ? "加载中…" : "加载更多对象"}</button>
        </div>}
      </> : tab === "overview" ? (
        overviewLoading && overview === null ? <section className="panel"><TableSkeleton columns={4} /></section>
        : !loading && accounts.length === 0 ? <NoAccountHint />
        : (overview ?? []).map((entry) => {
          const entryBuckets = entry.buckets ?? [];
          const usage = entry.usage;
          return <section className="panel" key={entry.account_id}>
            <div className="panel-heading account-buckets-heading">
              <h2>{entry.account_name}</h2>
              {usage && usage.total_bytes != null && <div className="overview-meta">
                <span>默认区域已用 {formatBytes(usage.total_bytes)}{usage.remaining_bytes != null && <> · 估算剩余 {formatBytes(usage.remaining_bytes, 2)} / {formatBytes(usage.free_tier_bytes)}</>}</span>
                <span className="usage-meter"><span style={{
                  width: `${Math.min(100, (usage.total_bytes / usage.free_tier_bytes) * 100)}%`,
                  background: usage.total_bytes / usage.free_tier_bytes > 0.85 ? "var(--warning)" : undefined,
                }} /></span>
              </div>}
              <a className="text-link" href={storageLink("buckets", entry.account_id, appliedPrefix)}>管理存储桶 <ArrowRight size={14} /></a>
            </div>
            {entry.error ? <div className="notice" role="alert">无法读取该账号的桶列表：{entry.error} <button className="text-link" disabled={overviewLoading} onClick={() => { setError(""); void loadOverview(); }}>重试</button></div>
              : usage?.usage_error ? <div className="notice">用量数据暂不可用：{usage.usage_error}</div> : null}
            <BucketListWarnings warnings={entry.warnings} retry={() => { setError(""); void loadOverview(); }} busy={overviewLoading} />
            {!entry.error && (entryBuckets.length === 0 ? <Empty>{entry.warnings?.length ? "已成功查询的管辖区中暂无存储桶，其他区域的结果尚未确认" : "该账号下暂无存储桶"}</Empty> : <div className="table-wrap"><table>
              <thead><tr><th>桶名称</th><th>用量</th><th>对象数</th><th>阵列状态</th></tr></thead>
              <tbody>{[...entryBuckets].sort((a, b) => Number(b.managed) - Number(a.managed) || a.name.localeCompare(b.name)).map((view) => <tr key={`${view.jurisdiction || "default"}:${view.name}`} className={view.managed ? "row-managed" : ""}>
                <td><strong>{view.name}</strong><small>{view.creation_date && <>创建于 {new Date(view.creation_date).toLocaleDateString()} · </>}{regionName(view.jurisdiction || "default")}</small></td>
                <td>{view.payload_bytes != null ? formatBytes(view.payload_bytes) : "—"}{view.usage_source === "index" ? <small>本地索引</small> : view.sampled_at && <small>采样于 {new Date(view.sampled_at).toLocaleString()}</small>}</td>
                <td>{view.object_count != null ? view.object_count.toLocaleString() : "—"}</td>
                <td>{overviewBucketStatus(view)}</td>
              </tr>)}</tbody>
            </table></div>)}
          </section>;
        })
      ) : tab === "buckets" ? !loading && accounts.length === 0 ? <NoAccountHint /> : <>
        <div className="context-bar"><SelectField label="账号" value={bucketAccountID} onChange={(id) => { window.location.hash = storageLink("buckets", id, appliedPrefix); }} options={accounts.map((account) => ({ value: account.id, label: account.name }))} placeholder="选择账号" disabled={busy || !accounts.length} /></div>
        <BucketListWarnings warnings={remoteWarnings} retry={() => void loadRemote()} busy={remoteLoading} />
        {!loading && !bucketAccountID ? <div className="inline-notice" role="alert">链接中的账号已不可用，请从上方选择其他账号。</div> : remoteError ? <>
          <div className="inline-notice">无法从 Cloudflare 拉取桶列表（{remoteError}），以下仅显示已登记的阵列桶，可手动登记。 <button type="button" className="text-link" onClick={() => void loadRemote()}>重试</button></div>
          <form className="form-band inline-form" onSubmit={addBucket}>
            <label>物理桶名称<input name="name" required /></label>
            <label className="checkbox-label"><input type="checkbox" name="adopted" />接管已有对象</label>
            <button className="primary" type="submit" disabled={!bucketAccountID || busy}><Plus size={16} />登记物理桶</button>
          </form>
          <section className="panel">{loading ? <TableSkeleton columns={5} /> : localBuckets.length === 0 ? <Empty>当前账号暂无本地登记</Empty> : <div className="table-wrap"><table>
            <thead><tr><th>桶名称</th><th>账号</th><th>实际 / 预留</th><th>状态</th><th /></tr></thead>
            <tbody>{localBuckets.map((bucket) => {
              const active = !bucket.lifecycle_state || bucket.lifecycle_state === "active";
              return <tr key={bucket.id}><td><strong>{bucket.name}</strong></td><td>{accounts.find((item) => item.id === bucket.account_id)?.name ?? bucket.account_id}</td><td>{formatBytes(bucket.storage_bytes)} / {formatBytes(bucket.reserved_storage_bytes)}<small>{bucket.usage_checked_at && !bucket.usage_checked_at.startsWith("0001") ? "上次核对 " + new Date(bucket.usage_checked_at).toLocaleString() : "尚未核对"}</small></td><td><Status value={bucket.lifecycle_state === "deleting" ? "running" : bucket.lifecycle_state === "delete_failed" ? "error" : bucket.health_status} label={bucket.lifecycle_state === "deleting" ? "正在删除" : bucket.lifecycle_state === "delete_failed" ? "删除失败" : undefined} /></td><td><div className="row-actions"><button className="icon-button" title="接管扫描" disabled={busy || !active} onClick={() => void schedule(`/api/v1/r2/buckets/${bucket.id}/adopt`)}><FolderInput size={15} /></button><button className="icon-button" title="孤立对象扫描" disabled={busy || !active} onClick={() => void schedule(`/api/v1/r2/buckets/${bucket.id}/orphans/scan`)}><ScanSearch size={15} /></button><button className="icon-button" title="仅移出阵列，不删除 Cloudflare 中的桶" disabled={!active} onClick={() => setUnlinkTarget(bucket)}><Unlink size={15} /></button></div></td></tr>;
            })}</tbody>
          </table></div>}</section>
        </> : <>
          {usageSummary && <Reveal><section className="stat-band bucket-stats" aria-label="存储用量">
            <div className="stat">
              <span>默认区域已用</span>
              <strong>{usageSummary.total_bytes != null ? formatBytes(usageSummary.total_bytes) : "—"}</strong>
              {usageSummary.total_bytes != null && <span className="usage-meter"><span style={{
                width: `${Math.min(100, (usageSummary.total_bytes / usageSummary.free_tier_bytes) * 100)}%`,
                background: usageSummary.total_bytes / usageSummary.free_tier_bytes > 0.85 ? "var(--warning)" : undefined,
              }} /></span>}
            </div>
            <div className="stat"><span>估算剩余 / {formatBytes(usageSummary.free_tier_bytes)}</span><strong>{usageSummary.remaining_bytes != null ? formatBytes(usageSummary.remaining_bytes, 2) : "—"}</strong></div>
            <div className="stat"><span>{remoteWarnings.length ? "当前可见的桶" : "存储桶"}</span><strong>{remoteList.length}</strong></div>
            <div className="stat"><span>已纳入阵列</span><strong>{managedCount}</strong></div>
          </section></Reveal>}
          <div className="bucket-intro">
            <span>纳入阵列后会自动扫描已有对象，完成后可在“对象”中查看。</span>
            <button type="button" className="primary" disabled={!bucketAccountID || busy} aria-expanded={creating} onClick={() => setCreating(!creating)}>
              {creating ? "收起" : <><Plus size={15} />新建存储桶</>}
            </button>
          </div>
          {creating && <form className="form-band inline-form" onSubmit={createRemoteBucket}>
            <label>新建存储桶
              <input autoFocus value={newBucketName} onChange={(event) => setNewBucketName(event.target.value)} placeholder="my-bucket" pattern="[a-z0-9][a-z0-9-]{1,61}[a-z0-9]" title="3–63 位小写字母、数字或连字符" required />
              <small className="field-hint">3–63 位小写字母、数字或连字符，首尾不能是连字符。会在 Cloudflare 创建空桶，之后可选择纳入阵列。</small>
            </label>
            <button className="primary" type="submit" disabled={!bucketAccountID || busy || !newBucketName.trim()}><Plus size={16} />创建存储桶</button>
          </form>}
          <section className="panel">
            <ListTools label="搜索存储桶" query={bucketQuery} onSearch={setBucketQuery} selected={bucketFilter} onFilter={setBucketFilter}
              filters={[
                { id: "all", name: "全部", count: remoteList.length },
                { id: "managed", name: "已纳入", count: managedCount },
                { id: "other", name: "未纳入", count: remoteList.length - managedCount },
              ]}
            />
            {usageSummary?.usage_error && <div className="notice">用量数据暂不可用：{usageSummary.usage_error}</div>}
            {loading || remoteLoading ? <TableSkeleton columns={6} /> : remoteList.length === 0 ?
              <Empty>{remoteWarnings.length ? "已查询的区域中暂无存储桶，其他区域尚未确认" : "该账号下暂无存储桶，可在上方新建"}</Empty> :
              visibleBuckets.length === 0 ? <Empty>没有符合条件的桶 <button className="text-link" onClick={clearBucketFilters}>清除筛选</button></Empty> :
              <div className="table-wrap"><table className="bucket-table">
              <thead><tr><th>桶名称</th><th>区域</th><th>用量</th><th>对象数</th><th>状态</th><th>操作</th></tr></thead>
              <tbody>{visibleBuckets.map((view) => {
                const local = view.bucket_id ? localBuckets.find((bucket) => bucket.id === view.bucket_id) : undefined;
                const jurisdiction = view.jurisdiction || "default";
                const supported = jurisdiction === "default";
                const job = findDeletionJob(view);
                const identityIssue = deletionIdentityIssue(view);
                const failed = !identityIssue && (job?.status === "failed" || view.deletion_status === "failed" || view.lifecycle_state === "delete_failed");
                const deleting = job?.status === "pending" || job?.status === "running" || (view.lifecycle_state === "deleting" && !failed);
                const active = !view.lifecycle_state || view.lifecycle_state === "active";
                const deleteActionLabel = view.remote_missing ? "清理远端已不存在的本地登记" : failed ? "重试删除存储桶" : "删除 Cloudflare 存储桶";
                const deleteDisabledReason = identityIssue || (deleting ? "删除任务正在执行，请等待任务完成。" : "");
                const showSeparateDeleteReason = Boolean(deleteDisabledReason) && (!identityIssue || Boolean(view.remote_unknown));
                const canScan = active && !view.remote_missing && !view.remote_unknown && !deleting && !!view.bucket_id;
                return <tr key={`${jurisdiction}:${view.name}`}>
                  <td><strong>{view.name}</strong>{view.creation_date && <small>创建于 {new Date(view.creation_date).toLocaleDateString()}</small>}</td>
                  <td data-label="区域">{regionName(jurisdiction)}</td>
                  <td data-label="用量">{view.payload_bytes != null ? formatBytes(view.payload_bytes) : "—"}{view.usage_source === "index" ? <small>本地索引</small> : view.sampled_at && <small>采样于 {new Date(view.sampled_at).toLocaleString()}</small>}</td>
                  <td data-label="对象数">{view.object_count != null ? view.object_count.toLocaleString() : "—"}</td>
                  <td data-label="状态">{renderRemoteBucketStatus(view)}
                    {view.bucket_id && scanned.includes(view.bucket_id) && <small>
                      <a className="text-link" href={findingsLink(view.bucket_id, bucketAccountID, appliedPrefix)}>查看扫描结果</a>
                    </small>}
                    {showSeparateDeleteReason && <small className="bucket-action-reason">{deleteDisabledReason}</small>}</td>
                  <td>{!supported ? <span className="field-hint">该区域仅支持查看</span> : <div className="row-actions">
                    {view.managed ? canScan && <button className="primary secondary-command" disabled={busy} onClick={() => void schedule(`/api/v1/r2/buckets/${view.bucket_id}/orphans/scan`)}>
                      <ScanSearch size={15} />扫描未收录
                    </button> : <button className="primary secondary-command" disabled={busy || deleting || !!identityIssue} onClick={() => void enroll(view)}>
                      <FolderInput size={15} />纳入阵列
                    </button>}
                    <MenuTrigger>
                      <Button className="more-actions" aria-label={`${view.name} 更多操作`} isDisabled={busy || deleting}>更多 <ChevronDown size={14} /></Button>
                      <Popover className="bucket-popover" placement="bottom end">
                        <Menu className="bucket-menu" aria-label={`${view.name} 的操作`}>
                          {view.managed && canScan && <MenuItem id="adopt" onAction={() => void schedule(`/api/v1/r2/buckets/${view.bucket_id}/adopt`)}>
                            <FolderInput size={15} />接管已有对象
                          </MenuItem>}
                          {view.managed && <MenuItem id="unlink" isDisabled={!local || !active} onAction={() => { if (local) setUnlinkTarget(local); }}>
                            <Unlink size={15} />仅移出阵列
                          </MenuItem>}
                          <MenuItem id="delete" className="delete-option" isDisabled={Boolean(deleteDisabledReason)} onAction={() => openRemoteDeletion(view)}>
                            {failed ? <RotateCcw size={15} /> : <Trash2 size={15} />}{deleteActionLabel}
                          </MenuItem>
                        </Menu>
                      </Popover>
                    </MenuTrigger>
                  </div>}</td>
                </tr>;
              })}</tbody>
            </table></div>}
          </section>
        </>}
      </> : <>
        <section className="panel scan-results">
          <div className="panel-heading account-buckets-heading">
            <h2>{findingBucket ? `扫描结果 · ${scanTarget ? bucketLabel(scanTarget) : findingBucket}` : "扫描发现"}</h2>
            {findingBucket && <a className="text-link" href={storageLink("maintenance", bucketAccountID, appliedPrefix)}>查看全部桶</a>}
          </div>
          {loading ? <TableSkeleton columns={5} /> : findings.length === 0 ?
            <Empty>{findingBucket ? "该桶暂无扫描发现" : "暂无扫描发现"} <a className="text-link" href={storageLink("buckets", scanTarget?.account_id ?? bucketAccountID, appliedPrefix)}>去物理桶扫描</a></Empty> :
            <div className="table-wrap"><table>
              <thead><tr><th>类型</th><th>物理桶</th><th>对象键</th><th>详情</th><th>发现时间</th></tr></thead>
              <tbody>{findings.map((finding) => <tr key={finding.id}>
                <td><Status value={finding.kind} /></td>
                <td>{buckets.find((item) => item.id === finding.physical_bucket_id)?.name ?? finding.physical_bucket_id}</td>
                <td className="mono">{finding.physical_key}</td>
                <td>{finding.detail ?? "—"}</td><td>{new Date(finding.found_at).toLocaleString()}</td>
              </tr>)}</tbody>
            </table></div>}
        </section>
        <section className="panel maintenance-panel">
          <div className="panel-heading"><h2>维护操作</h2></div>
          <div className="maintenance-item">
            <div><strong>恢复状态</strong><p>校对本地索引与 R2 的实际状态，续跑或清理中断的上传与删除。</p></div>
            <button className="primary secondary-command" disabled={busy} onClick={() => void schedule("/api/v1/r2/recovery")}><RotateCcw size={15} />执行</button>
          </div>
          <div className="maintenance-item">
            <div><strong>重建索引</strong><p>重新扫描已登记的物理桶，从 R2 重建本地对象索引。</p></div>
            <button className="primary secondary-command" disabled={busy} onClick={() => void schedule("/api/v1/r2/index/rebuild")}><RefreshCw size={15} />执行</button>
          </div>
        </section>
        {!sourceOptions.length ? <div className="bucket-intro"><span>迁移对象需要两个阵列桶，目标桶必须正常且可写。</span>
          <a className="text-link" href={storageLink("buckets", bucketAccountID, appliedPrefix)}>去管理存储桶 <ArrowRight size={14} /></a></div> :
        <form className="form-band rebalance-form" onSubmit={rebalance}>
          <SelectField label="源物理桶" value={sourceBucketID} onChange={(id) => { setSourceBucketID(id); setTargetBucketID(""); }} options={sourceOptions.map((bucket) => ({ value: bucket.id, label: bucketLabel(bucket) }))} required />
          <ArrowRightLeft size={18} />
          <SelectField label="目标物理桶" value={targetBucketID} onChange={setTargetBucketID} disabled={!sourceBucketID} options={targetOptions.map((bucket) => ({ value: bucket.id, label: bucketLabel(bucket) }))} required />
          <label>对象前缀<input name="prefix" placeholder="留空则迁移全部" /></label>
          <button className="primary" type="submit" disabled={!canMove || busy}><ArrowRightLeft size={15} />迁移对象</button>
        </form>}
      </>}</Reveal>
      <ConfirmDialog
        open={Boolean(move)}
        title="确认迁移对象"
        description={move ? `将“${bucketLabel(move.source)}”中${move.prefix ? `前缀为“${move.prefix}”的已索引对象` : "已索引的全部对象"}迁移至“${bucketLabel(move.target)}”。确认开始后台迁移？` : ""}
        confirmLabel="开始迁移"
        danger={false}
        onOpenChange={(open) => { if (!open) setMove(null); }}
        onConfirm={async () => {
          if (move) await submitJob("/api/v1/r2/rebalance", {
            source_bucket_id: move.source.id, target_bucket_id: move.target.id, prefix: move.prefix,
          });
        }}
      />
      <ConfirmDialog
        open={Boolean(unlinkTarget)}
        title="移出阵列"
        description={`仅移除“${unlinkTarget?.name ?? ""}”的本地登记？Cloudflare 中的存储桶和所有文件都会保留。`}
        confirmLabel="移除登记"
        onOpenChange={(open) => { if (!open) setUnlinkTarget(null); }}
        onConfirm={() => unlinkTarget ? unlinkBucket(unlinkTarget) : Promise.resolve()}
      />
      <BucketDeleteDialog
        open={Boolean(remoteDeleteTarget)}
        bucketName={remoteDeleteTarget?.view.name ?? ""}
        accountName={remoteDeleteTarget?.accountName}
        objectCount={remoteDeleteTarget?.view.object_count}
        initialMode="empty_only"
        remoteMissing={remoteDeleteTarget?.view.remote_missing}
        onOpenChange={(open) => { if (!open) setRemoteDeleteTarget(null); }}
        onConfirm={deleteRemoteBucket}
      />
    </>
  );
}
