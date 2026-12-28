import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";
import {fileURLToPath} from "node:url";

const html = fs.readFileSync(fileURLToPath(new URL("../panel/templates/dashboard.html", import.meta.url)), "utf8");
const source = html.slice(html.indexOf("// Latency testing"), html.lastIndexOf("</script>"))
  .replace(/\{\{t \.Lang "([^"]+)"\}\}/g, (_, key) => JSON.stringify(key))
  .replace(/\{\{url "([^"]+)"\}\}/g, (_, path) => JSON.stringify(path));
class Element {
  constructor(attrs = {}) {
    this.attrs = attrs; this.events = {}; this.children = []; this.value = "";
    this.style = {}; this.classList = {add(){}, remove(){}, toggle(){}};
  }
  addEventListener(type, fn) {this.events[type] = fn;}
  getAttribute(key) {return this.attrs[key];}
  setAttribute(key, value) {this.attrs[key] = value;}
  removeAttribute(key) {delete this[key];}
  set textContent(value) {this.value = value; this.children = [];}
  get textContent() {return this.value + this.children.map(child => child.textContent).join("");}
  appendChild(child) {this.children.push(child);}
  closest() {return this;}
}
const modeButtons = ["real", "google", "download", "upload"].map(mode => new Element({"data-mode": mode}));
const rows = ["de-1", "de-2"].map(name => {
  const tr = new Element({"data-tunnel": name});
  const output = new Element(), button = new Element();
  tr.querySelector = selector => selector.includes("latency") ? output : button;
  button.closest = () => tr;
  return {tr, output, button};
});
const tabs = new Element();
tabs.querySelectorAll = () => modeButtons;
const aggregate = new Element(), label = new Element(), title = new Element(), all = new Element();
const ids = {"probe-mode-tabs": tabs, "probe-aggregate": aggregate, "probe-aggregate-label": label, "probe-result-title": title, "probe-test-all": all};
for(const id of ["probe-window","probe-origin","probe-seconds"]) ids[id]=new Element();
aggregate.value="quick";
const requests = [];
vm.runInNewContext(source, {
  AbortController, setTimeout, clearTimeout,
  document: {
    getElementById: id => ids[id],
    querySelectorAll: selector => selector.includes("latency") ? rows.map(r=>r.output) :
      selector.includes("check-btn") ? rows.map(r=>r.button) : rows.map(r=>r.tr),
    createElement: () => new Element(),
  },
  fetch: (url, opts) => new Promise(resolve => requests.push({url, signal:opts.signal, raw:resolve, resolve: value => resolve({json: async()=>value})})),
});
const flush = () => new Promise(resolve => setImmediate(resolve));
const select = mode => tabs.events.click({target:modeButtons.find(b=>b.attrs["data-mode"]===mode)});
const speed = (direction, extras = {}) => ({ok:true,speed:{direction,bytes:100,expectedBytes:100,mbps:10,durationMs:80,completed:1,flows:1,...extras}});
select("upload");
assert.equal(label.hidden, false);
assert.equal(rows[0].output.attrs["data-label"], "probe.throughput");
assert.equal(modeButtons.find(b => b.attrs["data-mode"] === "upload").attrs["aria-pressed"], "true");
rows[0].button.events.click();
assert.match(requests[0].url, /mode=upload$/);
select("download"); select("upload"); // a stale response cannot repopulate even the same mode
assert.equal(requests[0].signal.aborted,true);
requests.shift().resolve(speed("upload"));
await flush();
assert.equal(rows[0].output.textContent, "—");
aggregate.value = "aggregate";
aggregate.events.change();
rows[0].button.events.click();
assert.match(requests[0].url, /mode=upload-aggregate$/);
requests.shift().resolve({ok:false,speed:{direction:"upload",bytes:0,expectedBytes:100,attemptedBytes:55,durationMs:2,completed:0,flows:3,error:"busy diagnostic"}});
await flush();
assert.match(rows[0].output.textContent, /busy diagnostic/);
assert.match(rows[0].output.textContent, /probe\.accepted: 0\/100 B/);
assert.match(rows[0].output.textContent, /probe\.attempted: 55 B/);
assert.doesNotMatch(rows[0].output.textContent, /probe\.receipt/);
rows[0].button.events.click();
requests.shift().resolve(speed("upload",{confirmation:"receipt",attemptedBytes:100}));
await flush();
assert.match(rows[0].output.textContent, /probe\.receipt: 100\/100 B/);
select("download");
assert.equal(rows[0].output.textContent, "—");
all.events.click();
await flush();
assert.equal(requests.length,1);
select("real");
assert.equal(requests[0].signal.aborted,true);
requests.shift().resolve(speed("download"));
await flush();
assert.equal(requests.length,0);
assert.equal(rows[0].output.textContent,"—");
assert.equal(all.disabled,false);
assert.equal(label.hidden,true);
assert.equal(rows[0].output.attrs["data-label"], "probe.latency");
select("google");
assert.equal(title.textContent, "probe.availability");
assert.equal(rows[0].output.attrs["data-label"], "probe.availability");
rows[0].button.events.click();
requests.shift().resolve({ok:false,google:"blocked",error:"connection refused"});
await flush();
assert.equal(rows[0].output.textContent,"connection refused");
select("download");
rows[0].button.events.click();
requests.shift().resolve({ok:false,speed:{error:"unavailable",expectedBytes:0,flows:0}});
await flush();
assert.equal(rows[0].output.textContent,"unavailable");
rows[0].button.events.click();
requests.shift().resolve(speed("download",{proxyProtocol:"SOCKS5"}));
await flush();
assert.match(rows[0].output.textContent,/10.00 Mbps/);
assert.match(rows[0].output.textContent,/SOCKS5/);
console.log("PROBE_DASHBOARD_MODE_AND_ACCOUNTING_PASS");

aggregate.value="4"; ids["probe-seconds"].value="3";ids["probe-origin"].value="1";
aggregate.events.change();
assert.equal(ids["probe-window"].hidden,false);
rows[0].button.events.click();
assert.match(requests[0].url,/mode=download&flows=4&seconds=3&origin=1$/);
requests.shift().resolve(speed("download",{window:{peakMbps:14.25,measuredBytes:1048576,measuredMs:2000,capped:true}}));
await flush();
assert.match(rows[0].output.textContent,/probe.average 10.00 Mbps/);
assert.match(rows[0].output.textContent,/probe.peak 14.25 Mbps/);
assert.match(rows[0].output.textContent,/probe.capped/);
ids["probe-origin"].events.change();
assert.equal(rows[0].output.textContent,"—");
console.log("WINDOW_PASS");
assert.match(html, /id="probe-seconds"[^>]*><option value="3">3 s<\/option><option value="5">5 s<\/option><\/select>/);
assert.match(html, /"probe.warm"}} 1\.5 s/);
ids["probe-seconds"].value="5";
ids["probe-seconds"].events.change();
rows[0].button.events.click();
assert.match(requests[0].url,/mode=download&flows=4&seconds=5&origin=1$/);
requests.shift().resolve(speed("download"));
await flush();
assert.match(html, /id="probe-origin"[^>]*><option value="auto">/);
ids["probe-origin"].value="auto";
ids["probe-origin"].events.change();
rows[0].button.events.click();
assert.match(requests[0].url,/origin=auto$/);
requests.shift().resolve(speed("download",{proxyProtocol:"socks",origin:"https://second.example"}));
await flush();
assert.match(rows[0].output.textContent,/socks · second\.example/);

for (const [response, expected] of [
  [{ok:false,status:502},"HTTP 502"],
  [{json:async()=>{throw new SyntaxError()}},"probe.invalid"],
  [{json:async()=>({})},"probe.invalid"]
]) {
  rows[0].button.events.click();
  requests.shift().raw(response);
  await flush();
  assert.equal(rows[0].output.textContent,expected);
  assert.equal(rows[0].button.disabled,false);
}
