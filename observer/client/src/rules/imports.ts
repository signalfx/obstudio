import type { Conversion, RulesDocument } from "./api";
import { yamlLanguage } from "@codemirror/lang-yaml";

export interface SourceDocument {
  name: string;
  format: "text" | "md" | "html" | "adf" | "pdf" | "docx";
  content: string;
  data?: string;
  issues: Conversion["issues"];
  url?: string;
  version?: number;
}

export type ImportedFile =
  | { kind: "rules"; name: string; yaml: string }
  | { kind: "document"; source: SourceDocument };

function rulesFileContent(content: string): string | null {
  const trimmed = content.trim();
  const fenced = trimmed.match(/^(`{3,}|~{3,})(?:yaml|yml|json)?[ \t]*\r?\n([\s\S]*?)\r?\n(`{3,}|~{3,})[ \t]*$/i);
  if (fenced) {
    const closesFence = new RegExp("^[ \\t]{0,3}" + fenced[1][0] + "{" + fenced[1].length + ",}[ \\t]*\\r?$", "m");
    if (!closesFence.test(fenced[3]) || closesFence.test(fenced[2])) return null;
  }
  const candidate = fenced ? fenced[2] : content;
  if (!/\b(?:apiVersion|scope)\b/.test(candidate)) return null;
  const firstLine = candidate.split(/\r?\n/).find(line => !/^\s*(?:#|%YAML|---\s*$|$)/.test(line)) ?? "";
  // An explicit Studio version also identifies a rules file that needs syntax fixes.
  if (/^["']?apiVersion["']?\s*:\s*["']?obstudio\.rules\//.test(firstLine)) return candidate;
  const tree = yamlLanguage.parser.parse(candidate);
  let firstError = Infinity;
  tree.iterate({ enter(node) { if (node.type.isError) firstError = Math.min(firstError, node.from); } });
  const documents = tree.topNode.getChildren("Document");
  if (documents.length !== 1) return null;
  const mapping = documents[0].getChild("BlockMapping") ?? documents[0].getChild("FlowMapping");
  if (!mapping) return null;
  const fields = new Map<string, string>();
  let explicitVersion = false;
  const scalar = (text: string) => {
    if (text.startsWith('"')) { try { return JSON.parse(text) as string; } catch { return text; } }
    return text.replace(/^'|'$/g, "").replace(/''/g, "'");
  };
  for (const pair of mapping.getChildren("Pair")) {
    const key = pair.getChild("Key");
    const value = pair.getChild("Literal") ?? pair.getChild("QuotedLiteral") ?? pair.getChild("BlockLiteral")?.getChild("BlockLiteralContent");
    if (key) {
      const name = scalar(candidate.slice(key.from, key.to));
      let text = "";
      if (value) {
        const raw = candidate.slice(value.from, value.to);
        text = value.name === "BlockLiteralContent" ? raw.trim() : scalar(raw);
      }
      fields.set(name, text);
      if (name === "apiVersion" && text.startsWith("obstudio.rules/") && value && value.to <= firstError) explicitVersion = true;
    }
  }
  return explicitVersion ||
    (firstError === Infinity && fields.get("scope") === "organization" && (fields.has("rules") || fields.has("guidance")))
    ? candidate : null;
}

export async function readRulesImport(file: File): Promise<ImportedFile> {
  if (file.size > 1024 * 1024)
    throw new Error("Choose a document smaller than 1 MiB or a rules file smaller than 256 KiB.");
  const extension = file.name.split(".").at(-1)?.toLowerCase();
  if (extension === "doc")
    throw new Error("Save this Word document as .docx and upload it again.");
  if (!file.size)
    throw new Error("This file is empty. Choose a file with rules or document text.");
  if (extension === "pdf" || extension === "docx") {
    const bytes = new Uint8Array(await file.arrayBuffer());
    let binary = "";
    for (let start = 0; start < bytes.length; start += 8192)
      binary += String.fromCharCode(...bytes.subarray(start, start + 8192));
    return {
      kind: "document",
      source: { name: file.name, format: extension, content: "", data: btoa(binary), issues: [] },
    };
  }
  let content: string;
  try {
    content = new TextDecoder("utf-8", { fatal: true }).decode(await file.arrayBuffer());
  } catch {
    throw new Error(
      "This file could not be read as text. Upload YAML, JSON, Markdown, HTML, PDF, Word (.docx), or a text file.",
    );
  }
  if (!content.trim())
    throw new Error("This file is empty. Choose a file with rules or document text.");
  const readyRules = rulesFileContent(content);
  if (readyRules !== null) {
    if (file.size > 256 * 1024) throw new Error("Rules files must be smaller than 256 KiB.");
    return { kind: "rules", name: file.name, yaml: readyRules };
  }
  let format: SourceDocument["format"] | undefined;
  let rules = extension === "yaml" || extension === "yml";
  if (extension === "json") {
    let value: unknown;
    try {
      value = JSON.parse(content);
    } catch {
      throw new Error("This JSON file is incomplete or invalid. Fix it and upload it again.");
    }
    if (value && typeof value === "object" && !Array.isArray(value)) {
      const object = value as Record<string, unknown>;
      if (object.type === "doc" && Array.isArray(object.content)) format = "adf";
      else rules = "apiVersion" in object || "rules" in object || "guidance" in object;
      if (!format && !rules && object.body && typeof object.body === "object") {
        const body = object.body as {
          atlas_doc_format?: { value?: unknown };
          storage?: { value?: unknown };
        };
        if (typeof body.atlas_doc_format?.value === "string") {
          let document: unknown;
          try {
            document = JSON.parse(body.atlas_doc_format.value);
          } catch {
            /* Invalid ADF is rejected below. */
          }
          if (
            document &&
            typeof document === "object" &&
            (document as { type?: string }).type === "doc" &&
            Array.isArray((document as { content?: unknown }).content)
          ) {
            content = body.atlas_doc_format.value;
            format = "adf";
          }
        } else if (typeof body.storage?.value === "string") {
          content = body.storage.value;
          format = "html";
        }
      }
    }
    if (!format && !rules)
      throw new Error("Upload a JSON rules file or a Confluence document exported as ADF.");
  } else if (["md", "markdown"].includes(extension ?? "")) format = "md";
  else if (["html", "htm"].includes(extension ?? "")) format = "html";
  else if (extension === "txt") format = "text";
  if (rules) {
    if (file.size > 256 * 1024) throw new Error("Rules files must be smaller than 256 KiB.");
    return { kind: "rules", name: file.name, yaml: content };
  }
  if (!format) throw new Error("Upload YAML, JSON, Markdown, HTML, PDF, Word (.docx), or a text file.");
  return {
    kind: "document",
    source: { name: file.name, format, content, issues: [] },
  };
}

export function diagnosticText(diagnostic: RulesDocument["diagnostics"][number]): string {
  if (diagnostic.field === "yaml") {
    const message = diagnostic.message.replace(/^parse rules:\s*(?:yaml:\s*)?/i, "");
    return `YAML ${message}`;
  }
  if (diagnostic.field === "rules" && /minItems.*got 0/.test(diagnostic.message))
    return "This rules file is empty. Add at least one rule.";
  return `${diagnostic.rule ? `${diagnostic.rule} → ` : ""}${diagnostic.field || "Rules file"}: ${diagnostic.message}`;
}
