import { ChevronDown, CircleAlert, Info } from "lucide-react";

export interface JurisdictionWarning {
  jurisdiction: string;
  http_status?: number;
  code?: number;
  message: string;
}

export function regionName(id: string) {
  return ({ default: "默认区域", eu: "欧盟", us: "美国", fedramp: "FedRAMP" } as Record<string, string>)[id] ?? id;
}

export function BucketListWarnings({ warnings = [], retry, busy }: {
  warnings?: JurisdictionWarning[];
  retry: () => void;
  busy: boolean;
}) {
  if (!warnings?.length) return null;
  // Only a permission denial limited to FedRAMP is informational. Do not mute
  // network failures, rate limits, expired tokens or missing default coverage.
  const optional = warnings.every((item) => item.jurisdiction === "fedramp" &&
    (item.code == null || item.code === 10003) &&
    (item.http_status === 403 || (item.http_status == null && /\bHTTP\s+403\b/i.test(item.message))));
  const missingDefault = warnings.some((item) => item.jurisdiction === "default");
  const names = warnings.map((item) => regionName(item.jurisdiction)).join("、");
  return <div className={`region-feedback${optional ? " optional" : ""}`} role={optional ? "status" : "alert"}>
    <details>
      <summary>
        {optional ? <Info size={15} /> : <CircleAlert size={16} />}
        <span>{optional ? "FedRAMP 未授权，不影响其他区域的桶" :
          `${names}查询失败，${missingDefault ? "默认区域的桶状态和总用量未确认" : "仅显示已获取的桶和本地登记"}`}</span>
        <span className="region-expand">详情 <ChevronDown size={14} /></span>
      </summary>
      <div className="region-details">
        {optional && <p>FedRAMP 是需要单独授权的合规区域。没有使用该区域时，无需修改令牌。需要访问时，请先向 Cloudflare 确认开通资格，再核对令牌权限。账号总量可能不完整。</p>}
        {warnings.map((warning) => <p key={warning.jurisdiction}><strong>{regionName(warning.jurisdiction)}</strong> · {warning.message}</p>)}
        {optional && <button type="button" className="text-link" disabled={busy} onClick={retry}>重新查询区域</button>}
      </div>
    </details>
    {!optional && <button className="text-link" disabled={busy} onClick={retry}>重试</button>}
  </div>;
}
