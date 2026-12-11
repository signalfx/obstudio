// @vitest-environment happy-dom
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { diagnosticText, readRulesImport } from "./imports";

it("shows the YAML location without repeating parser prefixes", () => {
  expect(diagnosticText({ field: "yaml", message: "parse rules: yaml: line 1: did not find expected node content" }))
    .toBe("YAML line 1: did not find expected node content");
});

describe("single rules import", () => {
  const ready = "apiVersion: obstudio.rules/v1alpha5\nscope: organization\nrules: []\nguidance:\n- id: R1\n  text: Keep logs private.\n";
  it.each(["rules.txt", "rules.md", "download", "policy.json"])("opens ready rules in %s without document conversion", async name => {
    expect(await readRulesImport(new File([ready], name))).toEqual({kind:"rules",name,yaml:ready});
  });
  it("recognizes reordered and quoted YAML keys and JSON saved as text", async () => {
    const reordered = "scope: organization\n'guidance': []\n'apiVersion': 'obstudio.rules/v1alpha5'\n";
    expect(await readRulesImport(new File([reordered],"policy.txt"))).toMatchObject({kind:"rules",yaml:reordered});
    const json=JSON.stringify({scope:"organization",apiVersion:"obstudio.rules/v1alpha5",guidance:[{id:"R1",text:"Keep logs private."}],rules:[]});
    expect(await readRulesImport(new File([json],"policy.md"))).toMatchObject({kind:"rules",yaml:json});
  });
  it("opens a file containing only fenced rules, and keeps syntax errors in the rules editor", async () => {
    expect(await readRulesImport(new File(["```yaml\n"+ready+"```"],"rules.md"))).toMatchObject({kind:"rules",yaml:ready.trimEnd()});
    const broken="apiVersion: obstudio.rules/v1alpha5\nrules: [";
    expect(await readRulesImport(new File([broken],"rules.txt"))).toMatchObject({kind:"rules",yaml:broken});
  });
  it.each([
    "scope: organization\napiVersion: obstudio.rules/v1alpha5\nrules: [",
    "'scope': organization\n'apiVersion': 'obstudio.rules/v1alpha5'\nrules: [",
    '{scope: organization, apiVersion: obstudio.rules/v1alpha5, rules: [',
    '{"scope": "organization", "apiVersion": "obstudio.rules/v1alpha5", "rules": [',
  ])("opens malformed explicit rules regardless of root key order", async content => {
    expect(await readRulesImport(new File([content], "policy.txt"))).toMatchObject({ kind: "rules", yaml: content });
  });
  it.each([">-", "|-"])("opens supported legacy rules with a %s version scalar without conversion", async style => {
    const original = readFileSync("../internal/organizationrules/testdata/rules-v1alpha2.yaml", "utf8");
    const yaml = original.replace("apiVersion: obstudio.rules/v1alpha2", `apiVersion: ${style}\n  obstudio.rules/v1alpha2`);
    for (const name of ["policy.txt", "policy.md", "policy.yaml"]) {
      expect(await readRulesImport(new File([yaml], name))).toMatchObject({ kind: "rules", yaml });
    }
    expect(await readRulesImport(new File(["```yaml\n" + yaml.trimEnd() + "\n```"], "policy.md"))).toMatchObject({ kind: "rules", yaml: yaml.trimEnd() });
    expect(await readRulesImport(new File([original], "policy.md"))).toMatchObject({ kind: "rules", yaml: original });
  });
  it("keeps documents containing rules examples as documents", async () => {
    const document="# Authoring guide\n\nFor example:\n\n```yaml\n"+ready+"```\n\nEdit these fields to match your policy.";
    expect(await readRulesImport(new File([document],"guide.md"))).toMatchObject({kind:"document"});
    expect(await readRulesImport(new File(["apiVersion: apps/v1\nkind: Deployment\n"],"guide.txt"))).toMatchObject({kind:"document"});
    const nested = "example:\n  apiVersion: obstudio.rules/v1alpha5\n  rules: [";
    expect(await readRulesImport(new File([nested], "guide.md"))).toMatchObject({kind:"document"});
  });
  it.each(["```", "~~~"])("preserves separate %s examples and the policy between them", async fence => {
    const content = fence + "yaml\n" + ready + fence + "\n\nRequest logs must omit credentials.\n\n" + fence + "yaml\n" + ready + fence;
    expect(await readRulesImport(new File([content], "policy.md"))).toMatchObject({ kind: "document", source: { content } });
  });
  it.each(["```", "~~~"])("loads a single %s block with a longer closing fence directly", async fence => {
    const content = fence + "yaml\n" + ready.trimEnd() + "\n" + fence + fence[0];
    expect(await readRulesImport(new File([content], "policy.md"))).toMatchObject({ kind: "rules", yaml: ready.trimEnd() });
  });
  it.each(["```", "~~~"])("preserves policy after a longer %s closing fence", async fence => {
    const content = fence + "yaml\n" + ready + fence + fence[0] + "\n\nRequest logs must omit credentials.\n\n" + fence + "yaml\n" + ready + fence;
    expect(await readRulesImport(new File([content], "policy.md"))).toMatchObject({ kind: "document", source: { content } });
  });
  it.each(["```", "~~~"])("keeps an indented %s fence inside a YAML text field", async fence => {
    const yaml = ready.replace("text: Keep logs private.", "text: |-\n    Example:\n    " + fence).trimEnd();
    const content = fence + "yaml\n" + yaml + "\n" + fence;
    expect(await readRulesImport(new File([content], "policy.md"))).toMatchObject({ kind: "rules", yaml });
  });
  it("reads actual Confluence API body exports through the same upload", async () => {
    const doc = {
      type: "doc",
      version: 1,
      content: [{ type: "paragraph", content: [{ type: "text", text: "Organization rules" }] }],
    };
    const exported = JSON.stringify({
      id: "123",
      body: {
        atlas_doc_format: { representation: "atlas_doc_format", value: JSON.stringify(doc) },
      },
    });
    expect(await readRulesImport(new File([exported], "confluence.json"))).toMatchObject({
      kind: "document",
      source: { format: "adf", content: JSON.stringify(doc) },
    });
    const html = "<h1>Organization rules</h1><p>Keep logs private.</p>";
    expect(
      await readRulesImport(
        new File([JSON.stringify({ body: { storage: { value: html } } })], "page.json"),
      ),
    ).toMatchObject({ kind: "document", source: { format: "html", content: html } });
  });
  it("distinguishes JSON rules from Confluence ADF by content", async () => {
    const yaml = JSON.stringify({
      apiVersion: "obstudio.rules/v1alpha4",
      scope: "organization",
      rules: [],
      guidance: [{ id: "G-LOG", text: "Keep logs private", review: "agent" }],
    });
    expect(await readRulesImport(new File([yaml], "org.JSON"))).toEqual({
      kind: "rules",
      name: "org.JSON",
      yaml,
    });
    const adf = JSON.stringify({
      type: "doc",
      version: 1,
      content: [
        {
          type: "paragraph",
          content: [{ type: "text", text: "Telemetry policy" }],
        },
      ],
    });
    expect(await readRulesImport(new File([adf], "export.JSON"))).toMatchObject({
      kind: "document",
      source: { format: "adf", content: adf },
    });
  });
  it.each([
    ["report.doc", "binary"],
    ["empty.pdf", ""],
    ["empty.txt", ""],
    ["wrong.json", JSON.stringify({ items: [] })],
    ["bad.json", "{"],
  ])("rejects unsupported or incomplete %s clearly", async (name, text) => {
    await expect(readRulesImport(new File([text], name))).rejects.toThrow();
  });
  it("rejects malformed UTF-8 and measures limits in bytes", async () => {
    await expect(
      readRulesImport(new File([new Uint8Array([255, 254, 255])], "policy.txt")),
    ).rejects.toThrow("read as text");
    await expect(readRulesImport(new File(["μ".repeat(150_000)], "rules.yml"))).rejects.toThrow(
      "256 KiB",
    );
    await expect(
      readRulesImport(new File(["x".repeat(1024 * 1024 + 1)], "policy.md")),
    ).rejects.toThrow("1 MiB");
    expect(await readRulesImport(new File(["x".repeat(300_000)], "policy.MARKDOWN"))).toMatchObject(
      { kind: "document", source: { format: "md" } },
    );
  });
});

it("labels document-level validation errors", () => {
  expect(diagnosticText({ field: "", message: "unsupported field" })).toBe(
    "Rules file: unsupported field",
  );
});
