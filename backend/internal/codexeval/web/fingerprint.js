"use strict";

const FP_CONFIG = /*FINGERPRINT_CONFIG*/{};
const fpSelected = new Set();
const fpExpanded = new Set();
const fpConcurrency = () => boundedInput("fp-concurrency", FP_CONFIG.requests, FP_CONFIG.requests);
const fpSavePrefs = () => store(PREF_STORE + ".fingerprint", { model: $("fp-model").value, concurrency: fpConcurrency() });
const fpPercent = (value) => value == null ? "—" : `${(value * 100).toFixed(1)}%`;

function fingerprintModelID(model) {
  const id = String(model || "").trim().toLowerCase().split("/").pop();
  return Object.hasOwn(FP_CONFIG.aliases, id) ? FP_CONFIG.aliases[id] : id;
}
function fingerprintComparison(r) {
  const a = r?.attribution;
  if (!a || !["completed", "partial"].includes(r.status)) return { tone: "neutral", symbol: "chart", label: "" };
  if (a.decision === "not_model") return { tone: "warn", symbol: "circle-alert", label: "不像语言模型回答" };
  return fingerprintModelID(r.model) === fingerprintModelID(a.prediction)
    ? { tone: "ok", symbol: "circle-check", label: "与测试模型一致" }
    : { tone: "warn", symbol: "shuffle", label: "与测试模型不一致" };
}

const FINGERPRINT_STATES = { failed: ["bad", "circle-x", "测试失败", "查看详情了解原因"], cancelled: ["neutral", "circle-pause", "测试已停止", ""] };

function fpOutcome(r) {
  const a = r?.attribution, state = FINGERPRINT_STATES[r?.status];
  if (state || !a) {
    const [tone, symbol, title, detail] = state || ["idle", "fingerprint", "等待测试", ""];
    return resultOutcome({ tone, symbol, titleHTML: title, detailHTML: detail });
  }
  const { tone, symbol, label } = fingerprintComparison(r);
  if (a.decision === "not_model") return resultOutcome({ tone, symbol, titleHTML: label, detailHTML: "数字序列的变化方式与语言模型不同，未生成排名" });
  const probability = a.probability != null ? `<span class="fingerprint-probability mono">${fpPercent(a.probability)}</span>` : "";
  return resultOutcome({
    tone, symbol,
    titleHTML: `<span class="fingerprint-prediction"><span>${esc(a.prediction_name)}</span>${probability}</span>`,
    detailHTML: `${label}${r.status === "partial" ? " · 部分结果" : ""}`,
  });
}

function fingerprintResultHTML(r) {
  const a = r.attribution, comparison = fingerprintComparison(r), scored = a.probability != null;
  if (a.decision === "not_model") return `${fpOutcome(r)}<p class="detail-note">评分会检查相邻数字的变化，以及最多相隔三位的数字有多接近。程序生成、排序或打乱顺序的数字可能触发这项判定。</p>`;
  return `<dl class="fingerprint-summary ${comparison.tone}"><div><dt>${comparison.label ? `${icon(comparison.symbol)}${comparison.label}` : "最接近的模型"}</dt><dd class="mono">${esc(a.prediction_name)}${scored ? `<small>${fpPercent(a.probability)}</small>` : ""}</dd></div><div><dt>模型家族</dt><dd>${esc(a.family_prediction_name)}</dd></div><div><dt>有效回答</dt><dd class="mono">${a.used_outputs} / ${FP_CONFIG.requests}</dd></div></dl>
    <div class="fingerprint-heading"><h3>候选模型排行</h3><span class="meta">${scored ? "归因概率" : "有效回答不足三条，不计算归因概率"}</span></div>
    <div class="fingerprint-ranking">${(a.results || []).map((c, i) => `<div class="fingerprint-rank"><span class="meta mono">${String(i + 1).padStart(2, "0")}</span><span class="mono fingerprint-rank-name">${esc(c.display_name)}</span><div class="fingerprint-bar" aria-hidden="true"><span style="width:${Math.max(0, Math.min(100, (c.probability || 0) * 100))}%"></span></div><span class="mono">${fpPercent(c.probability)}</span></div>`).join("")}</div>`;
}

const fingerprintSamplePart = (label, text, mono = false) => `<div class="fingerprint-sample-part"><div class="meta">${label}</div><pre${mono ? ' class="mono"' : ""}>${esc(text)}</pre></div>`;

function showFingerprintDetail(r) {
  const samples = r.samples || [];
  const sampleEntries = samples.map((s, i) => `<details class="fingerprint-sample">
    <summary>${icon("chevron-right", "chev")}挑战 ${i + 1}<span class="meta">${s.parsed_numbers} / ${s.expected_count} 个数字${s.attempts > 1 ? ` · 重试 ${s.attempts - 1} 次` : ""}</span><span class="verdict ${s.accepted ? "ok" : "err"}">${s.accepted ? "有效" : "未计入"}</span></summary>
    ${s.instructions ? fingerprintSamplePart("开发者指令", s.instructions) : ""}${fingerprintSamplePart("提示词", s.prompt)}${s.text ? fingerprintSamplePart("回答", s.text, true) : ""}${s.error ? `<p class="detail-warning">${esc(s.error)}</p>` : ""}
  </details>`).join("");
  $("fp-detail-body").innerHTML = `<p class="result-dialog-meta"><span class="mono">${esc(r.model)}</span> · ${esc(fmtTime(r.time))} · ${fmtSec(r.duration_ms)}${r.concurrency ? ` · 并发 ${esc(r.concurrency)}` : ""}</p>
    ${r.attribution && r.status === "partial" ? '<p class="detail-note">部分结果</p>' : ""}
    ${r.attribution && ["completed", "partial"].includes(r.status) ? fingerprintResultHTML(r) : fpOutcome(r)}
    ${r.error ? `<p class="detail-note detail-warning">${esc(r.error)}</p>` : ""}
    ${samples.length ? `<div class="fingerprint-heading"><h3>挑战记录</h3><span class="meta">${samples.reduce((n, s) => n + (s.attempts || 0), 0)} 次请求</span></div>${sampleEntries}` : ""}`;
}

function renderFingerprintRow(a) {
  const history = a.fingerprints || [], last = history.at(-1), p = a.fingerprint_running;
  return credentialRow({ type: "fp", credential: a, selected: fpSelected.has(a.id), open: fpExpanded.has(a.id), selectable: runnable("fp-", a),
    button: collectionButton("fp", a, p, "测试"), result: p ? collectionOutcome(p, p.total, true) : fpOutcome(last || {}), tested: !!(last || p),
    meta: `<div class="fingerprint-test-model mono">${esc(p?.model || last?.model || "—")}</div>${listTime(!p && last?.time)}`,
    history: () => [...history].reverse().map((r) => historyEntry("fp", a.id, r, fpOutcome(r))).join("") });
}
function renderFingerprints() {
  renderSelection("fp-", fpSelected, "测试");
  $("fp-clear").disabled = pending || !credentials.some((a) => a.fingerprints?.length);
  renderList("fp-", renderFingerprintRow);
}
function runFingerprint(body) {
  if (!$("fp-toolbar").reportValidity()) return;
  fpSavePrefs();
  return update("/start", { method: "POST", body: { type: "fingerprint", ...body, model: $("fp-model").value, concurrency: fpConcurrency() } }, "开始测试失败");
}
function initializeFingerprint() {
  const saved = stored(PREF_STORE + ".fingerprint") || {};
  $("fp-concurrency").max = FP_CONFIG.requests;
  $("fp-concurrency").value = saved.concurrency || FP_CONFIG.requests;
  $("fp-concurrency").value = fpConcurrency();
  for (const id of ["fp-model", "fp-concurrency"]) $(id).addEventListener("input", fpSavePrefs);
  $("fp-model").addEventListener("change", () => { fpSavePrefs(); renderFingerprints(); });
  $("fp-concurrency").addEventListener("change", () => { $("fp-concurrency").value = fpConcurrency(); fpSavePrefs(); });
  bindCollectionActions({ type: "fp", scope: "fingerprint", expanded: fpExpanded, renderRows: renderFingerprints, run: runFingerprint, showDetail: showFingerprintDetail });
}
