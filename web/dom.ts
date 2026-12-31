import React from "react";
// Render stateless React elements.
export function mount(root: HTMLElement, tree: React.ReactNode) {
  function append(parent: Element, child: React.ReactNode) {
    if (child == null || typeof child === "boolean") return;
    if (Array.isArray(child)) {
      child.forEach((x) => append(parent, x));
      return;
    }
    if (!React.isValidElement(child)) {
      parent.append(document.createTextNode(String(child)));
      return;
    }
    const { type } = child,
      props = child.props as Record<string, any>;
    if (type === React.Fragment) {
      append(parent, props.children);
      return;
    }
    if (typeof type === "function") {
      append(parent, (type as Function)(props));
      return;
    }
    const tag = String(type),
      svg = tag === "svg" || parent.namespaceURI?.endsWith("svg");
    const el = svg
      ? document.createElementNS("http://www.w3.org/2000/svg", tag)
      : document.createElement(tag);
    append(el, props.children);
    for (const [name, value] of Object.entries(props)) {
      if (name === "children" || value == null || value === false) continue;
      if (name.startsWith("on"))
        el.addEventListener(name.slice(2).toLowerCase(), value);
      else if (name === "style")
        Object.assign((el as HTMLElement).style, value);
      else if (name === "value" || name === "checked")
        (el as any)[name] = value;
      else
        el.setAttribute(
          name === "className"
            ? "class"
            : svg
              ? name
                  .replace(/[A-Z]/g, (m) => "-" + m.toLowerCase())
                  .replace("view-box", "viewBox")
                  .replace("preserve-aspect-ratio", "preserveAspectRatio")
              : name,
          value === true ? "" : String(value),
        );
    }
    parent.append(el);
  }
  const active = document.activeElement?.id,
    open = new Set(
      [...document.querySelectorAll("details[open]")].map((x) => x.id),
    );
  root.replaceChildren();
  append(root, tree);
  for (const el of root.querySelectorAll("details"))
    if (open.has(el.id)) el.open = true;
  if (active) document.getElementById(active)?.focus({ preventScroll: true });
}
