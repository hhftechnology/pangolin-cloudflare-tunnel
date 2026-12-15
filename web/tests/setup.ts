import { afterEach } from "vitest";
import { cleanup } from "@testing-library/react";

// jsdom has no animation engine. Browser tests exercise the real transition.
if (!Element.prototype.getAnimations)
  Object.defineProperty(Element.prototype, "getAnimations", {
    configurable: true,
    value: () => [],
  });

afterEach(() => {
  cleanup();
  localStorage.clear();
});
