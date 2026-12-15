import { afterEach } from "vitest";
import { cleanup } from "@testing-library/react";

// jsdom has no animation engine. Browser tests exercise the real transition.
if (!Element.prototype.getAnimations)
  Object.defineProperty(Element.prototype, "getAnimations", {
    configurable: true,
    value: () => [],
  });

// jsdom has no CSS.escape. YADS TreeList escapes the caller's ids with it.
if (!globalThis.CSS?.escape)
  Object.defineProperty(globalThis, "CSS", {
    configurable: true,
    value: {
      ...globalThis.CSS,
      escape: (value: string) =>
        value.replace(/[^\w-]/g, (char) => "\\" + char),
    },
  });

afterEach(() => {
  cleanup();
  localStorage.clear();
});
