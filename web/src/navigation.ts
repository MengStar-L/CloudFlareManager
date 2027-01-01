import { useSyncExternalStore } from "react";

function subscribe(onChange: () => void) {
  window.addEventListener("hashchange", onChange);
  return () => window.removeEventListener("hashchange", onChange);
}

// Keep tab and filter links usable with refresh, Back and Forward.
export function usePageParams() {
  const hash = useSyncExternalStore(subscribe, () => window.location.hash);
  return new URLSearchParams(hash.split("?", 2)[1] ?? "");
}

export function storageLink(tab: string, account = "", prefix = "") {
  const params = new URLSearchParams({ tab });
  if (account) params.set("account", account);
  if (prefix) params.set("prefix", prefix);
  return `#storage?${params}`;
}

export function findingsLink(bucketID: string, account = "", prefix = "") {
  return `${storageLink("maintenance", account, prefix)}&bucket=${encodeURIComponent(bucketID)}`;
}

const jobNames: Record<string, string> = {
  "account.capabilities.detect": "检测账号能力",
  "r2.bucket.delete-remote": "删除云端桶",
  "r2.bucket.adopt": "接管已有对象",
  "r2.bucket.orphans.scan": "扫描未收录对象",
  "r2.index.rebuild": "重建索引",
  "r2.state.recover": "恢复中断操作",
  "r2.objects.rebalance": "迁移桶内对象",
  "r2.physical.cleanup": "清理旧副本",
  "r2.account.capacity.sync": "同步存储用量",
  "r2.multipart.expire": "清理过期分片",
  "r2.files.move": "移动文件夹",
  "r2.files.delete": "删除文件夹",
};

export function jobLabel(type: string) {
  return jobNames[type] ?? type;
}
