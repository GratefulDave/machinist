// Finding the JSON in what a run wrote. It is untrusted and can be large, so the
// search is bounded: deep nesting is left as text, and one pass of failed
// matches cannot cost more than a few reads of the whole text.
const maxDepth = 60;

// jsonAt returns where the object or array opening at `start` closes, or -1.
function closing(text, start, budget) {
  let depth = 0;
  let quoted = false;
  for (let index = start; index < text.length && budget.left > 0; index += 1, budget.left -= 1) {
    const char = text[index];
    if (quoted) {
      if (char === "\\") index += 1;
      else if (char === '"') quoted = false;
      else if (char === "\n") return -1;
    } else if (char === '"') quoted = true;
    else if (char === "{" || char === "[") {
      depth += 1;
      if (depth > maxDepth) return -1;
    } else if ((char === "}" || char === "]") && --depth === 0) return index;
  }
  return -1;
}

// parseJSON returns the non-empty object or array a text is, or undefined.
export function parseJSON(source) {
  const text = source.trim();
  if (!/^[[{]/.test(text) || closing(text, 0, { left: text.length }) !== text.length - 1) return undefined;
  try {
    const value = JSON.parse(text);
    return Object.keys(value).length ? value : undefined;
  } catch {
    return undefined;
  }
}

// splitJSON cuts a text into the JSON that starts on a line of its own, or ends
// an action line, and the text around it. Fenced code is left to Markdown.
export function splitJSON(text) {
  const blocks = [];
  const budget = { left: text.length * 4 };
  const lines = /^(?:( {0,3}(?:```|~~~))|([ \t]*|▸ [^\n{[]*)([[{]))/gm;
  let fence = "";
  let written = 0;
  for (let match = lines.exec(text); match; match = lines.exec(text)) {
    if (match[1]) {
      const mark = match[1].trim();
      fence = !fence ? mark : fence === mark ? "" : fence;
      continue;
    }
    if (fence) continue;
    const start = match.index + match[2].length;
    const end = closing(text, start, budget);
    if (end < 0) {
      // JSON that was cut off keeps its lines, up to the next action.
      if (!/^[[{][ \t]*(?:["{[]|\r?\n)/.test(text.slice(start, start + 40))) continue;
      const action = text.indexOf("\n▸ ", start);
      const stop = action < 0 ? text.length : action;
      blocks.push({ text: text.slice(written, match.index), offset: written }, { plain: text.slice(match.index, stop), offset: match.index });
      written = stop;
      lines.lastIndex = stop;
      continue;
    }
    const rest = text.indexOf("\n", end + 1);
    if (text.slice(end + 1, rest < 0 ? text.length : rest).trim()) continue;
    const value = parseJSON(text.slice(start, end + 1));
    if (value === undefined) continue;
    blocks.push({ text: text.slice(written, start), offset: written }, { json: value, offset: start });
    written = end + 1;
    lines.lastIndex = written;
  }
  blocks.push({ text: text.slice(written), offset: written });
  return blocks.filter(block => block.text === undefined || block.text.trim());
}

// sentences splits one long paragraph, keeping inline code whole.
export function sentences(text) {
  const parts = [];
  let open = [];
  let ticks = 0;
  for (const piece of text.split(/(?<=[.!?])\s+(?=[A-Z`("])/)) {
    open.push(piece);
    ticks += piece.split("`").length - 1;
    if (ticks % 2 === 0) {
      parts.push(open.join(" "));
      open = [];
    }
  }
  return open.length ? [...parts, open.join(" ")] : parts;
}
