// @vitest-environment jsdom
import React from "react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { ConnectionDialog } from "./ConnectionDialog";
for (const method of ["showModal", "close"] as const) {
  if (!HTMLDialogElement.prototype[method]) Object.defineProperty(HTMLDialogElement.prototype, method, { configurable: true, value(this: HTMLDialogElement) { this.open = method === "showModal"; } });
}
afterEach(cleanup);
it("focuses the title, traps Tab in both directions and closes on Escape", async () => {
  const cancel = vi.fn(); const user = userEvent.setup();
  render(<ConnectionDialog provider="GitLab" server="https://gitlab.example.test" onCancel={cancel}>
    <button>Sign in with GitLab</button><button>Use access token</button><button>Cancel</button>
  </ConnectionDialog>);
  const dialog = screen.getByRole("dialog", { name: "Connect to GitLab" });
  expect(dialog.getAttribute("aria-modal")).toBe("true");
  expect(document.activeElement).toBe(screen.getByRole("heading", { name: "Connect to GitLab" }));
  await user.tab({ shift:true }); expect(document.activeElement).toBe(screen.getByRole("button", { name: "Cancel" }));
  await user.tab(); expect(document.activeElement).toBe(screen.getByRole("button", { name: "Sign in with GitLab" }));
  await user.keyboard("{Escape}"); expect(cancel).toHaveBeenCalledTimes(1);
});
it("keeps modified shortcuts and backdrop clicks from dismissing the dialog", () => {
  const cancel=vi.fn(); render(<ConnectionDialog provider="GitHub" server="https://github.com" onCancel={cancel}><button>Cancel</button></ConnectionDialog>);
  const dialog=screen.getByRole("dialog");
  fireEvent.keyDown(dialog,{key:"Escape",ctrlKey:true}); fireEvent.click(dialog);
  expect(cancel).not.toHaveBeenCalled();
  fireEvent(dialog,new Event("cancel", {bubbles:false,cancelable:true})); expect(cancel).toHaveBeenCalledTimes(1);
});
it("submits associated inputs to the original form from the portal", async () => {
  const submit=vi.fn(event=>event.preventDefault());
  const user=userEvent.setup();
  render(<><form id="original-form" onSubmit={submit}><input aria-label="File URL" value="https://gitlab.example.test/rules" readOnly/></form><ConnectionDialog provider="GitLab" server="https://gitlab.example.test" onCancel={()=>{}}>
    <label>Access token<input form="original-form" required type="password"/></label><button form="original-form" type="submit">Connect and load</button>
  </ConnectionDialog></>);
  await user.click(screen.getByRole("button",{name:"Connect and load"})); expect(submit).not.toHaveBeenCalled();
  await user.type(screen.getByLabelText("Access token"),"test-token");
  await user.click(screen.getByRole("button",{name:"Connect and load"})); expect(submit).toHaveBeenCalledTimes(1);
});

it("keeps Tab on usable actions while the token fieldset is disabled", async () => {
  const user = userEvent.setup();
  render(<ConnectionDialog provider="Confluence" server="https://wiki.example.test" onCancel={() => {}}>
    <fieldset disabled><label>Email<input type="email" /></label><label>API token<input type="password" /></label><button>Connect</button></fieldset>
    <input type="hidden" value="metadata" readOnly /><button>Cancel</button>
  </ConnectionDialog>);
  const cancel = screen.getByRole("button", { name: "Cancel" });
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(cancel);
  await user.tab();
  expect(document.activeElement).toBe(cancel);
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(cancel);
});
