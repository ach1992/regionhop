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
form("xui-form", {xui_url:"xui-url", xui_token:"xui-token"});
form("ssl-form", {ssl_cert:"ssl-cert", ssl_key:"ssl-key"});
el("upstream-mode").value = "none";
el("upstream-proxy").value = "socks5://127.0.0.1:1080";
el("upstream-v2ray").value = "fixture-v2ray";
el("xui-url").value = "http://example.test/a";
el("ssl-cert").value = "/fixture/old-cert";
el("ssl-key").value = "/fixture/old-key";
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

const xb=el("xui-test-btn"), sb=el("xui-sync-btn"), xo=el("xui-result"), xu=el("xui-url");
const xp="/settings/xui/test", xs="/settings/xui/sync";
xb.click(); r=take(xp);
xu.edit("http://example.test/b");
await finish(r,{ok:true,url:"https://example.test/a"});
assert.equal(xu.value,"http://example.test/b");
assert.equal(xo.textContent,"");
assert.equal(xb.disabled,false);
xb.click(); r=take(xp);
await finish(r,{ok:true,url:"https://example.test/b"});
assert.equal(xu.value,"https://example.test/b","unchanged draft retains intentional URL normalization");
assert.equal(xo.className,"test-result ok");
xb.click(); r=take(xp);
el("xui-token").edit("fixture-changed-token");
await reject(r);
assert.equal(xo.textContent,"");
assert.equal(xb.disabled,false);
xb.click(); r=take(xp);
sb.click(); let sync=take(xs);
await finish(sync,{ok:true,changed:true});
await finish(r,{ok:true,url:"http://example.test/obsolete"});
assert.equal(xu.value,"https://example.test/b");
assert.match(xo.textContent,/xui.synced/,"older test must not overwrite newer Sync feedback");
xu.edit("http://example.test/c");
assert.match(xo.textContent,/xui.synced/,"saved-config sync result is not draft-dependent");
assert.equal(sb.disabled,false);
xb.click(); r=take(xp);
await reject(r);
assert.equal(xo.className,"test-result err");
assert.equal(xb.disabled,false);

const ssl=el("ssl-xui-btn"), so=el("ssl-result"), cert=el("ssl-cert"), key=el("ssl-key");
const sp="/settings/ssl/from-xui", paths={ok:true,cert:"/fixture/found-cert",key:"/fixture/found-key"};
ssl.click(); r=take(sp);
cert.edit("/fixture/manual-cert");
key.edit("/fixture/manual-key");
await finish(r,paths);
assert.equal(cert.value,"/fixture/manual-cert");
assert.equal(key.value,"/fixture/manual-key");
assert.equal(so.textContent,"");
assert.equal(ssl.disabled,false);
ssl.click(); r=take(sp);
// Script/autofill without an event must also preserve the changed draft.
key.value="/fixture/autofilled-key";
await finish(r,paths);
assert.equal(cert.value,"/fixture/manual-cert");
assert.equal(key.value,"/fixture/autofilled-key");
assert.equal(so.textContent,"");
ssl.click(); r=take(sp);
await finish(r,paths);
assert.equal(cert.value,paths.cert);
assert.equal(key.value,paths.key);
assert.equal(so.className,"test-result ok");
ssl.click(); r=take(sp);
await finish(r,{ok:false,error:"fixture discovery failed"});
assert.equal(so.className,"test-result err");
assert.match(so.textContent,/fixture discovery failed/);
assert.equal(ssl.disabled,false);
ssl.click(); r=take(sp);
await reject(r);
assert.equal(so.className,"test-result err");
assert.equal(ssl.disabled,false);
assert.equal(requests.length,0);
console.log("SETTINGS_DRAFT_AND_REQUEST_IDENTITY_PASS");
