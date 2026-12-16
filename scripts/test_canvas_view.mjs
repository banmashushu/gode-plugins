// Unit-test the plugin's own view updates without a browser or a host process.
// Node is a test tool only. The offline page has no runtime dependencies.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { runInNewContext } from "node:vm";

const script = readFileSync(new URL("../plugins/gode.canvas/ui/canvas.js", import.meta.url), "utf8");

function mounted() {
  const fields = new Map();
  class Element extends EventTarget {
    classList = { toggle() {} };
    setAttribute() {}
    replaceChildren() {}
    append() {}
    getComputedTextLength() { return 40; }
  }
  function field(id) {
    if (!fields.has(id)) fields.set(id, new Element());
    return fields.get(id);
  }
  let update, camera, flush;
  const drafts = [], sent = [];
  const document = {
    getElementById: field, querySelector: field,
    createElementNS: () => new Element(), documentElement: new Element()
  };
  const gode = {
    postMessage(op) { sent.push(op); return true; },
    subscribe(fn) { update = fn; },
    setViewState(view) { camera = view; },
    setDraft(value) { drafts.push(value); }
  };
  runInNewContext(script, {
    window: { gode, addEventListener() {} }, document, structuredClone,
    setTimeout(fn) { flush = fn; }, clearTimeout() {},
    ResizeObserver: class { observe() {} }
  });
  function render(value) {
    update({
      viewState: { scale: 1.03, pan: {x: 30, y: 50}, fitMode: false, active: "n" },
      data: {title: value, nodes: [{id:"n", kind:"step", label:value, x:60, y:120}], edges:[]}
    });
    flush();
  }
  render("saved");
  return {field, document, render, drafts, sent, update, camera: () => camera};
}

test("page mount restores zoom, pan and selection", () => {
  const page = mounted();
  assert.equal(page.field("zoomLevel").textContent, "103%");
  assert.equal(page.camera().pan.x, 30);
  assert.equal(page.camera().active, "n");
});

test("another pane adding a node cannot retarget the current rename", () => {
  const page = mounted(), field = page.field("label");
  field.value = "rename-original";
  field.dispatchEvent(new Event("input"));
  page.update({revision: 1, viewVersion: 2, data: {title: "saved", nodes: [
    {id:"n", kind:"step", label:"saved", x:60, y:120},
    {id:"n2", kind:"step", label:"another", x:260, y:120}
  ], edges:[]}});
  field.onchange();
  assert.equal(page.sent.length, 1);
  assert.equal(page.sent[0].id, "n");
});

for (const action of ["rename","remove"]) {
  test("a concurrent " + action + " keeps the original draft available to copy", () => {
    const page = mounted(), field = page.field("label");
    field.dispatchEvent(new Event("compositionstart"));
    field.value = "pending";
    const nodes = action === "remove" ? [] : [{id:"n", kind:"step", label:"other", x:60, y:120}];
    page.update({revision: 1,viewVersion: 2,data: {title:"saved",nodes,edges:[]}});
    field.onchange();
    assert.equal(page.sent.length,0);
    assert.equal(field.value,"pending");
    assert.equal(page.field("inspector").hidden,false);
    assert.equal(page.drafts.at(-1),true);
  });
}

for (const id of ["title", "label"]) {
  test(id + " follows undo while focused but preserves an actual draft", () => {
    const page = mounted();
    const input = page.field(id);
    page.document.activeElement = input;
    page.render("changed");
    assert.equal(input.value, "changed");
    page.render("saved");
    assert.equal(input.value, "saved");
    input.value = "typing";
    input.dispatchEvent(new Event("input"));
    page.render("different");
    assert.equal(input.value, "typing");
    input.value = "different";
    input.dispatchEvent(new Event("blur"));
    assert.equal(page.drafts.at(-1), false);
    page.render("saved");
    assert.equal(input.value, "saved");
  });
}
