// Exercise the bundled UI with recorded Go handler results.
const assert = require("node:assert/strict");
class Element {
  constructor(tag) {
    this.tag = tag;
    this.children = [];
    this.style = {};
    this.on = {};
    this.classList = { remove() {}, add() {} };
  }
  append(node) {
    this.children.push(node);
  }
  setAttribute(name, value) {
    this[name] = value;
  }
  addEventListener(name, fn) {
    this.on[name] = fn;
  }
  replaceChildren() {
    this.children = [];
  }
  get textContent() {
    return this.children
      .map((n) => (typeof n === "string" ? n : n.textContent))
      .join("");
  }
  all() {
    return [
      this,
      ...this.children
        .filter((n) => n instanceof Element)
        .flatMap((n) => n.all()),
    ];
  }
  querySelectorAll(q) {
    return this.all().filter((n) =>
      q[0] === "#"
        ? n.id === q.slice(1)
        : q[0] === "."
          ? n.class?.split(" ").includes(q.slice(1))
          : q === "details[open]"
            ? n.tag === "details" && n.open
            : n.tag === q,
    );
  }
  querySelector(q) {
    return this.querySelectorAll(q)[0];
  }
  getBoundingClientRect() {
    return { top: 0 };
  }
  scrollIntoView() {}
}
async function test() {
 const states=JSON.parse(require("fs").readFileSync(0,"utf8"));
 globalThis.fetch=async(_,opts)=>{
   const q=opts.body?JSON.parse(opts.body):null;
   const state=states[!q?"initial":q.Run?"reopen":(q.Action||q.Question)?"run"+q.Cursor:q.Cursor===300?"late":"rewind"];
   return {ok:!!state,json:async()=>state};
 };
  const root = new Element("div");
  root.id = "app";
  globalThis.document = Object.assign(root, {
    body: new Element("body"),
    createTextNode: String,
    createElement: (t) => new Element(t),
    createElementNS: (ns, t) =>
      Object.assign(new Element(t), { namespaceURI: ns }),
    getElementById: (id) => root.querySelector("#" + id),
  });
  globalThis.window = { addEventListener() {}, clearTimeout };
  globalThis.requestAnimationFrame = (fn) => queueMicrotask(fn);

  const tick = () => new Promise((done) => setImmediate(done));
  const click = async (name) => {
    const buttons = root.querySelectorAll("button");
    const button = buttons.find((b) =>
      typeof name === "string"
        ? b.textContent.trim() === name
        : name.test(b.textContent),
    );
    assert.ok(button && !button.disabled, "missing or disabled button " + name);
    button.on.click({ currentTarget: button });
    await tick();
  };
  const panel = () => root.querySelector("#investigation").textContent;
  require("../cmd/vitalfork/dist/app.js");
  await tick();
  await click("Investigate causes");
  assert.match(panel(), /5 of 5 reviews complete/);
  assert.match(panel(), /5 temporary Sprites removed/);
  assert.match(panel(), /Coordinator’s synthesis/);
  assert.equal(
    root.querySelectorAll(".roleTabs")[0].querySelectorAll("button").length,
    5,
  );
  await click("Medication effects");
  assert.match(panel(), /The cough preceded admission/);
  await click(/Symptom history/);
  assert.match(panel(), /Observation \/ cough/);
  await click("Respiratory");
  assert.match(panel(), /Counterevidence/);
  await click("Independent challenge");
  assert.match(panel(), /Still unknown/);
  await click("Investigate at 11:00");
  assert.match(panel(), /Since 10:15 · 4 new chart entries/);
  await click("Medication effects");
  assert.match(panel(), /med-review/);
  await click("Reopen 10:15 investigation");
  assert.doesNotMatch(panel(), /later history|film|med-review/);
  assert.match(root.textContent, /Temperature38\.4 °C/);
  assert.match(root.textContent, /White cell count9\.8/);
  assert.match(root.textContent, /Rule C 10:15/);
  await click("10:10");
  assert.doesNotMatch(root.textContent, /room-b|Coordinator’s synthesis/);
  const q = root.querySelector("#question");
  q.value = "Investigate competing hypotheses";
  q.on.input({ currentTarget: q });
  q.on.keydown({ key: "Enter", currentTarget: q, preventDefault() {} });
  await tick();
  assert.match(panel(), /Investigation at 10:10/);
  assert.doesNotMatch(panel(), /room-b/);
  // Asking again after the sepsis concern is documented must survive the loading state.
  await click("13:00");
  assert.match(root.textContent, /first documented a sepsis concern at 12:30/);
  await click("Compare the rules from admission");
  assert.match(root.textContent, /Rule C was met at 10:15, 135 minutes earlier/);
  assert.match(root.textContent, /does not prove sepsis was present or missed/);
  assert.match(root.textContent, /12:00/);
  console.log(
    "PASS bundled dashboard launch, investigator tabs, source evidence, comparison, saved run, rewind and typed request",
  );
};

test().catch(err=>{console.error(err);process.exitCode=1});
