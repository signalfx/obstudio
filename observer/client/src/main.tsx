import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import "./styles.css";
import "./host/editor-theme.css";

const container = document.getElementById("root");

if (container === null) {
  throw new Error("Missing #root container.");
}

createRoot(container).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
