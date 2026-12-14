import { createRoot } from "react-dom/client";
import "@fontsource/inter/latin-400.css";
import "@fontsource/inter/latin-600.css";
import "@fontsource/inter/latin-700.css";
import "@fontsource-variable/geist-mono";
import "../yads/styles/theme.css";
import "./layout.css";
import { App } from "./App";

document.documentElement.classList.toggle(
  "dark",
  localStorage.getItem("theme") !== "light",
);
createRoot(document.getElementById("root")!).render(<App />);
