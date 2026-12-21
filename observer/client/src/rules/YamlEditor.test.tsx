// @vitest-environment happy-dom
import React, { createRef } from "react";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { EditorView, keymap } from "@codemirror/view";

import { YamlEditor, type YamlEditorHandle } from "./YamlEditor";

afterEach(() => { cleanup(); document.body.className = ""; });
function view() {
  return EditorView.findFromDOM(screen.getByRole("textbox", { name: "Rules YAML" }))!;
}
describe("YAML code editor", () => {
  it("uses the editor's light theme at startup and the existing dark default in a browser", () => {
    document.body.className = "vscode-light";
    const rendered = render(<YamlEditor value="rules: []" onChange={() => {}} />);
    expect(view().state.facet(EditorView.darkTheme)).toBe(false);
    rendered.unmount();
    document.body.className = "";
    render(<YamlEditor value="rules: []" onChange={() => {}} />);
    expect(view().state.facet(EditorView.darkTheme)).toBe(true);
  });
  it("follows live editor theme changes without losing edits, selection, focus, or undo", async () => {
    document.body.className = "vscode-dark";
    const changed = vi.fn();
    render(<YamlEditor value="rules: []" onChange={changed} />);
    const editor = view();
    act(() => {
      editor.focus();
      editor.dispatch({ changes: { from: 9, insert: "\n# unsaved" }, userEvent: "input.type" });
    });
    for (const [name, dark] of [["vscode-light", false], ["vscode-high-contrast", true], ["vscode-high-contrast-light", false], ["vscode-dark", true]] as const) {
      await act(async () => { document.body.className = name; });
      await waitFor(() => expect(editor.state.facet(EditorView.darkTheme)).toBe(dark));
      expect(view()).toBe(editor);
      expect(editor.state.doc.toString()).toBe("rules: []\n# unsaved");
      expect(editor.state.selection.main.anchor).toBe(0);
      expect(document.activeElement).toBe(editor.contentDOM);
      expect(changed).toHaveBeenCalledTimes(1);
    }
    act(() => { editor.contentDOM.blur(); expect(editor.state.facet(keymap).flat().find(binding => binding.key === "Mod-z")!.run!(editor)).toBe(true); });
    expect(editor.state.doc.toString()).toBe("rules: []");
  });
  it("renders YAML syntax and line numbers with an accessible editor name", async () => {
    const value = "scope: organization\nrules: []\n# author comment";
    render(<YamlEditor value={value} onChange={() => {}} />);
    expect(view().state.doc.toString()).toBe(value);
    expect(screen.getByRole("textbox", { name: "Rules YAML" }).getAttribute("aria-multiline")).toBe(
      "true",
    );
    await waitFor(() => expect(document.querySelector(".cm-line span[class]")).not.toBeNull());
    expect(document.querySelector(".cm-lineNumbers")).not.toBeNull();
    expect(view().contentDOM.getAttribute("spellcheck")).toBe("false");
  });
  it("preserves edits and undo history while React accepts new text, and handles external files", () => {
    const changed = vi.fn();
    const rendered = render(<YamlEditor value="scope: organization" onChange={changed} />);
    const editor = view();
    act(() =>
      editor.dispatch({
        changes: { from: editor.state.doc.length, insert: "\nrules: []" },
        userEvent: "input.type",
      }),
    );
    expect(changed).toHaveBeenLastCalledWith("scope: organization\nrules: []");
    rendered.rerender(<YamlEditor value={"scope: organization\nrules: []"} onChange={changed} />);
    expect(view()).toBe(editor);
    act(() => {
      expect(
        editor.state
          .facet(keymap)
          .flat()
          .find((binding) => binding.key === "Mod-z")!.run!(editor),
      ).toBe(true);
    });
    expect(changed).toHaveBeenLastCalledWith("scope: organization");
    act(() => {
      expect(
        editor.state
          .facet(keymap)
          .flat()
          .find((binding) => binding.key === "Mod-y")!.run!(editor),
      ).toBe(true);
    });
    act(() => editor.dispatch({ changes: { from: 0, to: 7 }, userEvent: "delete.backward" }));
    const count = changed.mock.calls.length;
    rendered.rerender(<YamlEditor value="rules: [new-file]" onChange={changed} />);
    expect(editor.state.doc.toString()).toBe("rules: [new-file]");
    expect(changed).toHaveBeenCalledTimes(count);
    act(() =>
      expect(
        editor.state
          .facet(keymap)
          .flat()
          .find((binding) => binding.key === "Mod-z")!.run!(editor),
      ).toBe(false),
    );
    expect(editor.state.doc.toString()).toBe("rules: [new-file]");
    expect(editor.contentDOM.classList.contains("cm-lineWrapping")).toBe(true);
    rendered.rerender(<YamlEditor value="scope: organization" disabled onChange={changed} />);
    expect(editor.contentDOM.getAttribute("contenteditable")).toBe("false");
  });
  it("supports programmatic focus, releases Tab, and becomes read-only while busy", () => {
    const ref = createRef<YamlEditorHandle>();
    const rendered = render(<YamlEditor ref={ref} value="rules: []" onChange={() => {}} />);
    act(() => ref.current!.focus());
    expect(document.activeElement).toBe(view().contentDOM);
    const tab = new KeyboardEvent("keydown", {
      key: "Tab",
      code: "Tab",
      bubbles: true,
      cancelable: true,
    });
    view().contentDOM.dispatchEvent(tab);
    expect(tab.defaultPrevented).toBe(false);
    rendered.rerender(<YamlEditor ref={ref} value="rules: []" disabled onChange={() => {}} />);
    expect(view().contentDOM.getAttribute("contenteditable")).toBe("false");
  });
});
