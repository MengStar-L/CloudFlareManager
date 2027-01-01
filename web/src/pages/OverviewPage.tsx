import { useCallback, useEffect, useRef, useState } from "react";
import { ArrowUpRight, Boxes, FolderOpen } from "lucide-react";
import { animate, useReducedMotion } from "motion/react";
import { jobLabel, storageLink } from "../navigation";
import { api } from "../api";
import type { Account, R2Object } from "../types";
import { ErrorBanner, PageHeader, RefreshButton, Status, formatBytes } from "../components/UI";
import { Reveal } from "../components/Motion";
import { TableSkeleton } from "../components/Skeleton";

interface AIUsageSummary {
  accounts: Array<{ estimated_used_neurons: number }>;
}

interface Summary {
  object_count: number;
  active_jobs: number;
  duplicate_mappings: number;
  recent: R2Object[];
}

export function OverviewPage() {
  const [accounts, setAccounts] = useState<Account[]>([]);
  const [summary, setSummary] = useState<Summary | null>(null);
  const [jobs, setJobs] = useState<Array<Record<string, unknown>>>([]);
  const objects = summary?.recent ?? [];
  const epoch = useRef(0);
  const [usage, setUsage] = useState<AIUsageSummary>({ accounts: [] });
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    const token = ++epoch.current;
    setError("");
    // allSettled：任一数据源失败时，其余的仍照常展示。
    const [accountData, overviewData, jobData, usageData] = await Promise.allSettled([
      api.get<{ accounts: Account[] }>("/api/v1/accounts"),
      api.get<Summary>("/api/v1/overview"),
      api.get<{ jobs: Array<Record<string, unknown>> }>("/api/v1/jobs?limit=8"),
      api.get<AIUsageSummary>("/api/v1/ai/usage"),
    ]);
    if (token !== epoch.current) return;
    if (accountData.status === "fulfilled") setAccounts(accountData.value.accounts ?? []);
    if (overviewData.status === "fulfilled") setSummary(overviewData.value);
    if (jobData.status === "fulfilled") setJobs(jobData.value.jobs ?? []);
    if (usageData.status === "fulfilled") setUsage(usageData.value);
    const failed = [accountData, overviewData, jobData, usageData]
      .filter((item): item is PromiseRejectedResult => item.status === "rejected");
    if (failed.length > 0) setError((failed[0].reason as Error).message);
    setLoading(false);
  }, []);

  useEffect(() => { void load(); }, [load]);

  const neurons = usage.accounts.reduce((sum, item) => sum + Number(item.estimated_used_neurons ?? 0), 0);

  return (
    <>
      <PageHeader title="概览" actions={<>
        <a className="quick-link" href={storageLink("buckets")}><Boxes size={16} />管理存储桶</a>
        <a className="quick-link" href="#files"><FolderOpen size={16} />打开文件</a>
        <RefreshButton onRefresh={load} />
      </>} />
      {error && <ErrorBanner message={error} onClose={() => setError("")} />}
      {!!summary?.duplicate_mappings && <div className="notice" role="alert">检测到 {summary.duplicate_mappings} 组重复物理映射。已保护相关文件，请先核对索引，勿直接删除。</div>}
      <Reveal><section className="stat-band" aria-label="关键指标">
        <Stat href="#accounts" label="Cloudflare 账号" value={String(accounts.length)} />
        <Stat href="#storage" label="索引对象" value={String(summary?.object_count ?? "—")} />
        <Stat href="#ai" label="今日估算 Neurons" value={neurons.toFixed(2)} />
        <Stat href="#activity?status=active" label="活动任务" value={String(summary?.active_jobs ?? "—")} />
      </section></Reveal>
      <div className="two-column">
        <Reveal delay={.06}><section className="panel">
          <div className="panel-heading"><h2>账号状态</h2><a className="text-link" href="#accounts">管理账号 <ArrowUpRight size={14} /></a></div>
          {loading ? <TableSkeleton columns={3} /> : <div className="table-wrap">
            <table><thead><tr><th>账号</th><th>状态</th><th>能力</th></tr></thead><tbody>
              {accounts.map((account) => <tr key={account.id}>
                <td><strong>{account.name}</strong><small>{account.cloudflare_account_id}</small></td>
                <td><Status value={account.health_status} /></td>
                <td>{account.capabilities?.filter((item) => item.available).length ?? 0} / {account.capabilities?.length ?? 0}</td>
              </tr>)}
              {accounts.length === 0 && <tr><td colSpan={3} className="table-empty"><a className="text-link" href="#accounts">添加第一个 Cloudflare 账号</a></td></tr>}
            </tbody></table>
          </div>
          }
        </section></Reveal>
        <Reveal delay={.11}><section className="panel">
          <div className="panel-heading"><h2>最近对象</h2><a className="text-link" href="#storage">全部对象 <ArrowUpRight size={14} /></a></div>
          {loading ? <TableSkeleton columns={3} /> : <div className="table-wrap">
            <table><thead><tr><th>对象键</th><th>大小</th><th>状态</th></tr></thead><tbody>
              {objects.slice(0, 8).map((object) => <tr key={object.key}>
                <td className="mono">{object.key}</td><td>{formatBytes(object.size)}</td><td><Status value={object.state} /></td>
              </tr>)}
              {objects.length === 0 && <tr><td colSpan={3} className="table-empty">暂无对象</td></tr>}
            </tbody></table>
          </div>
          }
        </section></Reveal>
      </div>
      <Reveal delay={.16}><section className="panel compact-panel">
        <div className="panel-heading"><h2>最近任务</h2><a className="text-link" href="#activity">全部任务 <ArrowUpRight size={14} /></a></div>
        {loading ? <TableSkeleton columns={4} /> : <div className="table-wrap"><table><thead><tr><th>类型</th><th>状态</th><th>进度</th><th>更新时间</th></tr></thead><tbody>
          {jobs.map((job) => <tr key={String(job.id)}><td title={String(job.type)}>{jobLabel(String(job.type))}</td><td><Status value={String(job.status)} /></td><td>{Math.round(Number(job.progress) * 100)}%</td><td>{job.updated_at ? new Date(String(job.updated_at)).toLocaleString() : "—"}</td></tr>)}
          {jobs.length === 0 && <tr><td colSpan={4} className="table-empty">暂无任务</td></tr>}
        </tbody></table></div>}
      </section></Reveal>
    </>
  );
}

function Stat({ label, value, href }: { label: string; value: string; href: string }) {
  return <a className="stat" href={href}><span>{label} <ArrowUpRight size={14} /></span><AnimatedValue value={value} /></a>;
}

function AnimatedValue({ value }: { value: string }) {
  const reduced = useReducedMotion();
  const previous = useRef(0);
  const [display, setDisplay] = useState(value);

  useEffect(() => {
    const next = Number(value);
    if (reduced || !Number.isFinite(next)) { setDisplay(value); previous.current = Number.isFinite(next) ? next : 0; return; }
    const decimals = value.includes(".") ? value.split(".")[1].length : 0;
    const controls = animate(previous.current, next, {
      duration: .55,
      ease: [0.22, 1, 0.36, 1],
      onUpdate: (current) => setDisplay(current.toFixed(decimals)),
    });
    previous.current = next;
    return () => controls.stop();
  }, [reduced, value]);

  return <strong>{display}</strong>;
}
