import test from "node:test";
import assert from "node:assert/strict";

const { parseHash, navigate } = await import("../shell/router.js");

test("every documented hash parses to its route", () => {
  const cases = [
    ["", { name: "grains", params: {} }],
    ["#", { name: "grains", params: {} }],
    ["#/", { name: "grains", params: {} }],
    ["#/grains", { name: "grains", params: {} }],
    ["#/grains/", { name: "grains", params: {} }],
    ["#/apps", { name: "apps", params: {} }],
    ["#/market", { name: "market", params: {} }],
    ["#/trash", { name: "trash", params: {} }],
    ["#/sharing", { name: "sharing", params: {} }],
    ["#/published", { name: "published", params: {} }],
    ["#/api-tokens", { name: "api-tokens", params: {} }],
    ["#/account/sessions", { name: "account/sessions", params: {} }],
    ["#/account/profile", { name: "account/profile", params: {} }],
    ["#/activity", { name: "activity", params: {} }],
    [
      "#/grain/grain123",
      { name: "grain", params: { id: "grain123", path: "" } },
    ],
    [
      "#/grain/grain123/sub/page",
      { name: "grain", params: { id: "grain123", path: "sub/page" } },
    ],
    [
      "#/share-grain/grain123",
      { name: "share-grain", params: { id: "grain123", viewId: "" } },
    ],
    [
      "#/share-grain/grain123?view=view456",
      { name: "share-grain", params: { id: "grain123", viewId: "view456" } },
    ],
    [
      "#/view/view123",
      { name: "view", params: { id: "view123", path: "" } },
    ],
    [
      "#/view/view123/sub/page",
      { name: "view", params: { id: "view123", path: "sub/page" } },
    ],
    [
      "#/grain-settings/grain123",
      { name: "grain-settings", params: { id: "grain123" } },
    ],
    [
      "#/shared/token-abc_123",
      { name: "shared", params: { token: "token-abc_123" } },
    ],
  ];
  for (const [hash, want] of cases) {
    assert.deepEqual(parseHash(hash), want, `parseHash(${JSON.stringify(hash)})`);
  }
});

test("unknown hashes fall back to the grain list", () => {
  assert.deepEqual(parseHash("#/nope"), { name: "grains", params: {} });
  assert.deepEqual(parseHash("#/grainx/abc"), {
    name: "grains",
    params: {},
  });
});

test("leading slashes and hashes are stripped like Navigate", () => {
  assert.deepEqual(parseHash("#//apps//"), { name: "apps", params: {} });
  assert.deepEqual(parseHash("/#/market"), { name: "market", params: {} });
});

test("navigate sets location.hash", () => {
  const location = { hash: "" };
  navigate("#/trash", location);
  assert.equal(location.hash, "#/trash");
});
