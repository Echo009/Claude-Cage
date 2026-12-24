import React from "react";
import { useTranslation } from "./interface-language.mjs";

export function AccountIconNumber({ number, y }) {
  const digits = String(number);
  return <text x="12" y={y} dominantBaseline="central" textAnchor="middle"
    fill="currentColor" stroke="none" fontFamily="var(--ui-font-family, system-ui, sans-serif)"
    fontSize={digits.length === 1 ? 12 : digits.length === 2 ? 10 : 8} fontWeight="700"
    {...(digits.length > 2 ? { textLength: 13, lengthAdjust: "spacingAndGlyphs" } : {})}>{digits}</text>;
}

// Keep the account number legible in conversation rows.
// The outline inherits the chrome color; the face uses the same UI font.
export function AgentIcon({ accountNumber, size = 20, status, label }) {
  const tr = useTranslation();
  const number = Number.isInteger(accountNumber) && accountNumber > 0 ? String(accountNumber) : "";
  const account = number && tr("Agent · 账号 {0}", number);
  let shape, face, center = 12;
  switch (status) {
    case "history":
      shape = <path d="M3 4v5h5M3.5 9a9 9 0 1 1-.1 5" />;
      face = <path d="M12 7v5l3 2" />;
      break;
    case "running":
      shape = <circle className="spin" cx="12" cy="12" r="9.5" strokeDasharray="46 14" style={{transformOrigin:"center"}} />;
      face = <path fill="currentColor" stroke="none" d="M10 7.5 17 12l-7 4.5z" />;
      break;
    case "approval":
      shape = <path d="M3 7a4 4 0 0 1 4-4h10a4 4 0 0 1 4 4v8a4 4 0 0 1-4 4h-6l-6 3v-3.5A4 4 0 0 1 3 15Z" />;
      face = <path strokeWidth="2.25" d="M12 7v4.5M12 15v.1" />;
      center = 11;
      break;
    default:
      shape = <><path d="M12 3v3M2 11v5m20-5v5" /><rect x="4" y="6" width="16" height="15" rx="4" /></>;
      face = <path d="M8.5 11v2m7-2v2M9 17h6" />;
      center = 14;
  }
  return <svg className="agent-icon" data-status={status} width={size} height={size} viewBox="0 0 24 24"
    fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round"
    role="img" aria-label={[label, account].filter(Boolean).join(" · ") || "Agent"}>
    {shape}
    {number ? <AccountIconNumber number={number} y={center} /> : face}
  </svg>;
}
