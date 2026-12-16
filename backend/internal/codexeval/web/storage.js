"use strict";
const PREF_STORE = "sub2api-codex-eval.prefs";
const MASK_STORE = "sub2api-codex-eval.masked";

function stored(name) {
  try { return JSON.parse(localStorage.getItem(name)); } catch (_) { return null; }
}
function store(name, value) {
  try { localStorage.setItem(name, JSON.stringify(value)); } catch (_) {}
}
