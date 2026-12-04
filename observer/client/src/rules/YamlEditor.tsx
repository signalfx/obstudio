import React, { forwardRef, useEffect, useImperativeHandle, useRef } from "react";
import { basicSetup } from "codemirror";
import { yaml } from "@codemirror/lang-yaml";
import { Compartment, EditorState } from "@codemirror/state";
import { EditorView, placeholder } from "@codemirror/view";
import { HighlightStyle, indentUnit, syntaxHighlighting } from "@codemirror/language";
import { tags } from "@lezer/highlight";
import { useDarkEditor } from "../host/editor-theme";

export interface YamlEditorHandle {
  focus(): void;
}
interface Props {
  value: string;
  disabled?: boolean;
  visible?: boolean;
  onChange(value: string): void;
}
const colors = HighlightStyle.define([
  { tag: tags.propertyName, color: "var(--syntax-property, #8cbfff)" },
  { tag: tags.string, color: "var(--syntax-string, #a6dba0)" },
  { tag: [tags.bool, tags.null, tags.number], color: "var(--syntax-number, #f0b981)" },
  { tag: tags.comment, color: "var(--syntax-comment, #94a3b8)", fontStyle: "italic" },
  { tag: [tags.punctuation, tags.meta], color: "var(--syntax-punctuation, #c4adf7)" },
]);
const theme = (dark: boolean) => EditorView.theme(
  {
    "&": { backgroundColor: "var(--chrome-2)", color: "var(--text)", fontSize: "var(--font-body)" },
    "&.cm-focused": { outline: "2px solid var(--accent)", outlineOffset: "2px" },
    ".cm-content": { caretColor: "var(--text)", padding: "10px 0" },
    ".cm-line": { padding: "0 10px" },
    ".cm-scroller": { fontFamily: "var(--font-family-mono)", lineHeight: "1.6", overflow: "auto" },
    ".cm-gutters": {
      backgroundColor: "var(--chrome)",
      color: "var(--text-soft)",
      borderColor: "var(--border-soft)",
    },
    ".cm-activeLine, .cm-activeLineGutter": { backgroundColor: "var(--hover, #132036)" },
    ".cm-cursor, .cm-dropCursor": { borderLeftColor: "var(--text)" },
    "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection": {
      backgroundColor: "var(--editor-selection, #264b73)",
    },
    ".cm-panels, .cm-tooltip": {
      backgroundColor: "var(--chrome)",
      color: "var(--text)",
      borderColor: "var(--border)",
    },
    ".cm-searchMatch": { backgroundColor: "var(--editor-search-match, #59471b)", outline: "1px solid var(--editor-search-border, #9b7b34)" },
    ".cm-placeholder": { color: "var(--text-soft)" },
  },
  { dark },
);

export const YamlEditor = forwardRef<YamlEditorHandle, Props>(function YamlEditor(
  { value, disabled = false, visible = true, onChange },
  ref,
) {
  const container = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const onChangeRef = useRef(onChange);
  const editable = useRef(new Compartment());
  const appearance = useRef(new Compartment());
  const dark = useDarkEditor();
  const darkRef = useRef(dark);
  const disabledRef = useRef(disabled);
  const createState = useRef<((text: string) => EditorState) | null>(null);
  disabledRef.current = disabled;
  darkRef.current = dark;
  onChangeRef.current = onChange;
  useImperativeHandle(ref, () => ({ focus: () => view.current?.focus() }), []);
  useEffect(() => {
    if (!container.current) return;
    createState.current = (text) =>
      EditorState.create({
        doc: text,
        extensions: [
          basicSetup,
          yaml(),
          indentUnit.of("  "),
          EditorView.lineWrapping,
          appearance.current.of(theme(darkRef.current)),
          syntaxHighlighting(colors),
          editable.current.of([
            EditorView.editable.of(!disabledRef.current),
            EditorState.readOnly.of(disabledRef.current),
          ]),
          EditorView.contentAttributes.of({
            "aria-label": "Rules YAML",
            "aria-describedby": "rules-yaml-help",
            spellcheck: "false",
          }),
          placeholder("Upload a rules file or document, or write rules here."),
          EditorView.updateListener.of((update) => {
            if (update.docChanged) onChangeRef.current(update.state.doc.toString());
          }),
        ],
      });
    const editor = new EditorView({ parent: container.current, state: createState.current(value) });
    view.current = editor;
    return () => {
      view.current = null;
      editor.destroy();
    };
  }, []);
  useEffect(() => {
    const editor = view.current;
    if (editor && createState.current && value !== editor.state.doc.toString())
      editor.setState(createState.current(value));
  }, [value]);
  useEffect(() => {
    view.current?.dispatch({
      effects: editable.current.reconfigure([
        EditorView.editable.of(!disabled),
        EditorState.readOnly.of(disabled),
      ]),
    });
  }, [disabled]);
  useEffect(() => {
    view.current?.dispatch({ effects: appearance.current.reconfigure(theme(dark)) });
  }, [dark]);
  useEffect(() => {
    if (visible) view.current?.requestMeasure();
  }, [visible]);
  return <div className="rules-yaml-editor" ref={container} />;
});
