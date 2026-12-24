import React, { useRef, useState } from "react";
import { InlineSelect } from "./inline-select";
import { activeInterfaceLanguage, useTranslation } from "./interface-language.mjs";
import { customPrice, modelPrices, standardPrice } from "./token-pricing.mjs";

function draftPrice(model, prices) {
  const previous = customPrice(prices,model) ?? null;
  return {model, previous, fields:previous ?? standardPrice(model) ?? {}};
}

export function TokenPrices({ models, model, prices, unpriced, missing, busy, load }) {
  const tr = useTranslation();
  const locale = activeInterfaceLanguage();
  const [draft,setDraft] = useState(null);
  const [error,setError] = useState("");
  const [saving,setSaving] = useState(false);
  const toggle = useRef(null);
  const reasons = {rate:tr("缺少单价"),duration:tr("缺少缓存时长"),tier:tr("缺少分档信息")};
  const gaps = new Map();
  for (const row of missing) {
    const label = row.model+" · "+reasons[row.missing];
    gaps.set(label,(gaps.get(label) || 0) + row.unpriced);
  }
  const options = [...new Set([...missing.map(row=>row.model),...models,...Object.keys(prices || {}),...modelPrices.keys()])].filter(id=>id!=="unknown");
  const choose = id => {
    setDraft(draftPrice(id,prices));
    setError("");
  };
  const close = () => {
    setDraft(null);
    toggle.current.focus();
  };
  const save = async action => {
    const {model,previous,fields} = draft;
    const price = action==="price" ? Object.fromEntries(Object.entries(fields).map(([key,value])=>[key,Number(value)])) : undefined;
    setSaving(true);
    try {
      if (await load({action,model,previous,price})) close();
    } catch (e) {
      setError(e.message);
      if (e.status===409) await load();
    } finally { setSaving(false); }
  };
  const fields = [["input",tr("输入")],["output",tr("输出")],["read",tr("缓存读取")],
    ["write_5m",tr("写入 5 分钟")],["write_1h",tr("写入 1 小时")]];
  const high = draft && standardPrice(draft.model,true);
  return <section className="token-prices">
    <div className="token-price-summary">
      <span>{tr("按公开价或自定义单价估算美元费用，不代表订阅扣费、剩余额度或实际账单。")}</span>
      <button type="button" ref={toggle} aria-expanded={!!draft} disabled={saving}
        onClick={()=>draft ? close() : choose(model!=="all" && model!=="unknown" ? model : options[0])}>{tr("模型单价")}</button>
    </div>
    {unpriced>0 && <details className="token-unpriced">
      <summary>{tr("未定价的 {0} Token 未计入合计",unpriced.toLocaleString(locale))}</summary>
      {[...gaps].map(([name,count])=><p key={name}>{name} · {tr("{0} Token",count.toLocaleString(locale))}</p>)}
    </details>}
    {draft && <form className="token-price-editor" onSubmit={e=>{e.preventDefault(); if(!busy) save("price");}}>
      <div className="token-price-model">
        <label>{tr("模型")}<InlineSelect editable aria-label={tr("选择或输入模型 ID")} value={draft.model}
          disabled={saving} required maxLength={128} onValueChange={choose}>
          {options.map(id=><option key={id} value={id}>{id}</option>)}
        </InlineSelect></label>
        <span>{tr("美元 / 百万 Token")} · {draft.previous ? tr("自定义") : high ? "Anthropic · 2026-12-24" : tr("未定价")}</span>
      </div>
      <div className="token-price-fields">
        {fields.map(([key,label])=><label key={key}>{label}
          <input type="number" min="0" step="any" required disabled={saving} value={draft.fields[key] ?? ""}
            onChange={e=>setDraft({...draft,fields:{...draft.fields,[key]:e.target.value}})} />
        </label>)}
      </div>
      {high && high!==standardPrice(draft.model) && !draft.previous &&
        <p>{tr("单次输入含缓存超过 10 万 Token 时，标准价依次为 {0}。",fields.map(([key])=>high[key]).join(" / "))}</p>}
      <p>{tr("自定义单价保存在本机，按模型 ID 对所有历史用量统一重算。")}</p>
      {error && <p className="token-error" role="alert">{tr(error)}</p>}
      <div className="token-price-actions">
        {draft.previous && <button type="button" disabled={busy} onClick={()=>save("reset-price")}>{tr("恢复默认")}</button>}
        <button type="button" disabled={saving} onClick={close}>{tr("取消")}</button>
        <button type="submit" disabled={busy}>{tr("保存")}</button>
      </div>
    </form>}
  </section>;
}
