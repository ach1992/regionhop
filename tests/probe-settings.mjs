import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";
import {fileURLToPath} from "node:url";

// Exercise the actual template's request handlers with deterministic delayed
// responses. No network, service configuration, or browser dependency in CI.
const html = fs.readFileSync(process.argv[2] || fileURLToPath(new URL("../panel/templates/settings.html", import.meta.url)), "utf8");
const source = html.slice(html.indexOf("  function $(id)"), html.indexOf("  // Auto restart:"))
  .replace(/\{\{t \.Lang "([^"]+)"\}\}/g, (_, key) => JSON.stringify(key))
  .replace(/\{\{url "([^"]+)"\}\}/g, (_, path) => JSON.stringify(path));

class Element {
  constructor(value = "", form = null) {
    this.value = value; this.form = form; this.disabled = false;
    this.textContent = ""; this.className = "test-result"; this.listeners = {};
  }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  emit(type) {
    for (const fn of this.listeners[type] || []) fn({target: this});
    if (this.form) for (const fn of this.form.listeners[type] || []) fn({target: this});
  }
  click() { if (!this.disabled) this.emit("click"); }
  edit(value, event = "input") { this.value = value; this.emit(event); }
}
const elements = {};
const el = id => elements[id] ||= new Element();
function form(id, fields) {
  const f = el(id);
  f.fields = Object.entries(fields).map(([name, field]) => {
    el(field).form = f;
    return [name, el(field)];
  });
  return f;
}
form("upstream-form", {upstream_mode:"upstream-mode", upstream_proxy_url:"upstream-proxy", upstream_v2ray:"upstream-v2ray"});
el("upstream-mode").value = "none";
el("upstream-proxy").value = "socks5://127.0.0.1:1080";
el("upstream-v2ray").value = "fixture-v2ray";
const requests = [];
vm.runInNewContext("(function(){\n" + source + "\n})();", {
  document: {getElementById: el}, location:{host:"example.test",pathname:"/settings"},
  FormData: class { constructor(f) { return f.fields.map(([name, field])=>[name,field.value]); } },
  URLSearchParams,
  fetch: (path, options) => new Promise((resolve,reject) => requests.push({
    path, body:options.body?.toString(), resolve: value=>resolve({json:async()=>value}), reject
  })),
});
const flush = () => new Promise(resolve=>setImmediate(resolve));
const take = path => {
  const r = requests.shift();
  assert.equal(r?.path,path);
  return r;
};
const finish = async (r,value) => { r.resolve(value); await flush(); };
const reject = async r => { r.reject(Error("fixture network failure")); await flush(); };
const mode = el("upstream-mode"), ub = el("upstream-test-btn"), uo = el("upstream-test-result");
const up = "/settings/upstream/test";
const good = {ok:true,ip:"192.0.2.1",latencyMs:25};
assert.equal(ub.disabled,true);
mode.edit("proxy","change"); ub.click();
let r=take(up);
assert.match(r.body,/upstream_mode=proxy/);
mode.edit("v2ray","change");
await finish(r,good);
assert.equal(uo.textContent,"","stale proxy result must not validate V2Ray");
assert.equal(ub.disabled,false);
ub.click(); r=take(up);
assert.match(r.body,/upstream_mode=v2ray/);
mode.edit("none","change");
assert.equal(ub.disabled,true);
await reject(r);
assert.equal(uo.textContent,"");
assert.equal(ub.disabled,true);
mode.edit("v2ray","change"); ub.click(); r=take(up);
await finish(r,good);
assert.equal(uo.className,"test-result ok");
assert.match(uo.textContent,/192\.0\.2\.1/);
el("upstream-v2ray").edit("edited");
assert.equal(uo.textContent,"");
ub.click(); r=take(up);
mode.edit("proxy","change");
assert.equal(ub.disabled,true,"a serialized upstream test remains busy");
mode.edit("v2ray","change");
await finish(r,good);
assert.equal(uo.textContent,"","edit then revert still invalidates the old request");
ub.click(); r=take(up);
await finish(r,{ok:false,error:"fixture upstream error"});
assert.equal(uo.className,"test-result err");
assert.match(uo.textContent,/fixture upstream error/);
assert.equal(ub.disabled,false);

assert.equal(el("ssl-link").href,"https://example.test/settings");
assert.match(html,/name="ssl_cert"/);
assert.match(html,/name="ssl_key"/);
assert.equal(requests.length,0);
console.log("SETTINGS_DRAFT_AND_REQUEST_IDENTITY_PASS");
