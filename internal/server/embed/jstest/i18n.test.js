import test from "node:test";
import assert from "node:assert/strict";

const { makeL10N, loadCatalog } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");

const catalog = {
  plain: "Hello",
  greet: "Hi {name}",
  pair: "{0}-{1}",
  items: { one: "{count} item", other: "{count} items" },
  partial: "A {0}",
};
const fallback = {
  partial: "Fallback {0}",
  onlyEnglish: "English only",
};

test("t translates placeholders, maps and plurals", () => {
  const l10n = makeL10N(catalog, fallback);
  assert.equal(l10n.t("plain"), "Hello");
  assert.equal(l10n.t("greet", { name: "Ada" }), "Hi Ada");
  assert.equal(l10n.t("pair", "a", "b"), "a-b");
  assert.equal(l10n.t("items", 1), "1 item");
  assert.equal(l10n.t("items", 2), "2 items");
  assert.equal(l10n.t("items", 0), "0 items");
  assert.equal(l10n.t("items", { count: 1 }), "1 item");
  assert.equal(l10n.t("items", { count: 5 }), "5 items");
  // Unresolved named placeholders stay literal, like the Go helper.
  assert.equal(l10n.t("greet", "Ada"), "Hi {name}");
  // Missing keys return the key; keys absent from the primary catalog fall
  // back to the fallback catalog.
  assert.equal(l10n.t("no.such.key"), "no.such.key");
  assert.equal(l10n.t("partial", "x"), "A x");
  assert.equal(l10n.t("onlyEnglish"), "English only");
});

test("missing keys return the key and empty messages fall back", () => {
  const l10n = makeL10N({ empty: "" }, { empty: "Non-empty" });
  assert.equal(l10n.t("empty"), "Non-empty");
  assert.equal(l10n.t("absent"), "absent");
});

test("loadCatalog fetches the locale endpoint and returns matched+catalog", async () => {
  const calls = [];
  configureAPI({
    fetch: async (path, init) => {
      calls.push({ path, init });
      return {
        ok: true,
        status: 200,
        text: async () =>
          JSON.stringify({ locale: "en", messages: { plain: "Hello" } }),
      };
    },
  });
  try {
    const loaded = await loadCatalog("pt-BR");
    assert.equal(loaded.locale, "en");
    assert.deepEqual(loaded.catalog, { plain: "Hello" });
    assert.equal(calls.length, 1);
    assert.equal(calls[0].path, "/shell/api/locale/pt-BR");
    assert.equal(calls[0].init.credentials, "same-origin");
    // GET requests never carry the CSRF header.
    assert.equal("X-Tempest-CSRF" in calls[0].init.headers, false);
  } finally {
    resetAPI();
  }
});
