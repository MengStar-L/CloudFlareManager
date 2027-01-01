import { Search, X } from "lucide-react";
import type { ReactNode } from "react";

export function ListTools({ label, query, onSearch, filters, selected, onFilter, children }: {
  label: string;
  query: string;
  onSearch: (value: string) => void;
  filters?: { id: string; name: string; count: number }[];
  selected?: string;
  onFilter?: (value: string) => void;
  children?: ReactNode;
}) {
  return <div className="list-tools">
    {filters && <div className="list-filters" role="group" aria-label="按状态筛选">
      {filters.map(({ id, name, count }) => <button type="button" key={id} aria-pressed={id === selected} onClick={() => onFilter?.(id)}>
        {name} <span>{count}</span>
      </button>)}
    </div>}
    <div className="list-search">
      <Search size={15} />
      <input type="search" aria-label={label} placeholder={label} value={query} onChange={(event) => onSearch(event.target.value)} />
      {query && <button type="button" aria-label="清除搜索" onClick={() => onSearch("")}><X size={15} /></button>}
    </div>
    {children}
  </div>;
}
