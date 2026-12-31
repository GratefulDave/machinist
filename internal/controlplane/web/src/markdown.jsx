import React from "react";
import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";

// The text is untrusted. react-markdown keeps raw HTML as text and drops links
// with a scripting protocol. An image becomes a link, so showing a job fetches
// nothing from elsewhere.
const components = {
  a: ({ node, children, ...props }) => <a {...props} target="_blank" rel="noopener noreferrer">{children}</a>,
  img: ({ src, alt }) => src ? <a href={src} target="_blank" rel="noopener noreferrer">{alt || src}</a> : alt || null,
  table: ({ node, ...props }) => <div className="markdown-table"><table {...props} /></div>,
};

// MarkdownText renders Markdown written by a person or an agent.
export function MarkdownText({ text, className = "" }) {
  return <div className={`markdown ${className}`.trim()}>
    <Markdown remarkPlugins={[remarkGfm]} components={components}>{text}</Markdown>
  </div>;
}
