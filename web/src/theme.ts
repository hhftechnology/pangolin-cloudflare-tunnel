type Theme = "dark" | "light";

let memory: Theme | undefined;

export function readTheme(): Theme {
  if (memory) return memory;
  try {
    memory = localStorage.getItem("theme") === "light" ? "light" : "dark";
  } catch {
    // Storage is optional; the sign-in screen must not depend on it.
    memory = "dark";
  }
  return memory;
}

export function saveTheme(theme: Theme) {
  memory = theme;
  try {
    localStorage.setItem("theme", theme);
  } catch {
    // The selection still applies for this page.
  }
}
