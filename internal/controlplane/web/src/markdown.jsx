import React from "react";
import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { JsonTree } from "./json-tree.jsx";
import { parseJSON } from "./json-blocks.js";

// The text is untrusted. react-markdown keeps raw HTML as text and drops links
// with a scripting protocol. An image becomes a link, so showing a job fetches
// nothing from elsewhere.
const components = {
  a: ({ node, children, ...props }) => <a {...props} target="_blank" rel="noopener noreferrer">{children}</a>,
  img: ({ src, alt }) => src ? <a href={src} target="_blank" rel="noopener noreferrer">{alt || src}</a> : alt || null,
  // A code block that is JSON opens and closes; the text stays under Raw.
  pre: ({ node, children, ...props }) => {
    const value = parseJSON(String(children?.props?.children ?? ""));
    return value === undefined ? <pre {...props}>{children}</pre> : <JsonTree value={value} />;
  },
  table: ({ node, ...props }) => <div className="markdown-table"><table {...props} /></div>,
};

// An agent writes "[error]: refused", "__init__.py" and steps numbered 2, 5, 9.
// Markdown would hide the first, unmark the second and renumber the third, so
// each stays as it was written.
function asWritten() {
  const data = this.data();
  (data.micromarkExtensions ||= []).push({ disable: { null: ["definition", "gfmFootnoteDefinition", "characterReference"] } });
  return (tree, file) => {
    const source = String(file.value);
    const at = node => node.position?.start.offset;
    const visit = node => {
      if (node.type === "list" && node.ordered) {
        for (const item of node.children) {
          const number = /^\d+/.exec(source.slice(at(item), at(item) + 10));
          if (number) item.data = { ...item.data, hProperties: { value: Number(number[0]) } };
        }
      }
      if (!node.children) return;
      node.children = node.children.flatMap(child => {
        visit(child);
        if ((child.type !== "emphasis" && child.type !== "strong") || source[at(child)] !== "_") return [child];
        const mark = { type: "text", value: child.type === "strong" ? "__" : "_" };
        return [mark, ...child.children, mark];
      });
    };
    visit(tree);
  };
}

// Thousands of nested quotes or lists on one line overflow the parser's stack.
const tooDeep = /^(?:[ \t]*(?:>|[-*+](?=[ \t])|\d{1,9}[.)](?=[ \t]))){100}|^[ \t]{200,}(?:>|[-*+]|\d{1,9}[.)])[ \t]/m;

// Whatever still breaks the parser shows as written, not as a blank page.
class Fallback extends React.Component {
  state = { failed: false };
  static getDerivedStateFromError() { return { failed: true }; }
  componentDidUpdate(before) {
    if (before.text !== this.props.text && this.state.failed) this.setState({ failed: false });
  }
  render() {
    return this.state.failed ? <pre className="run-plain">{this.props.text}</pre> : this.props.children;
  }
}

// MarkdownText renders Markdown written by a person or an agent.
export function MarkdownText({ text, className = "" }) {
  return <div className={`markdown ${className}`.trim()}>
    {tooDeep.test(text) ? <pre className="run-plain">{text}</pre> : <Fallback text={text}>
      <Markdown remarkPlugins={[[remarkGfm, { singleTilde: false }], asWritten]} components={components}>{text}</Markdown>
    </Fallback>}
  </div>;
}
