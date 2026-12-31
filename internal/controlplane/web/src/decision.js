// What a job asks its owner, in words. It reads only what Machinist and the
// pull request already say.

// asksOwner reports whether the job waits for its owner. A job that waits for
// CI, a runner or an agent does not, and nor does one whose pull request is
// merged or closed.
export function asksOwner(ticket) {
  if (ticket?.state === "waiting") return true;
  if (ticket?.state !== "pr_ready") return false;
  if (ticket.pr_state === "merged" || ticket.pr_state === "closed") return false;
  const state = ticket.merge_state || "";
  return state !== "merged" && state !== "waiting for CI" && !state.startsWith("cannot merge");
}

export const branchName = ticket => ticket?.base_branch || "the default branch";

const marker = /\[Held by Merge Confidence: critical risk axis detected\.\]/;
const label = /(the pull request|issue \S+#\d+) has the label "([^"]+)"/g;
const sentence = text => {
  const trimmed = text.trim().replace(/^[;,:.\s]+|[;\s]+$/g, "");
  if (!trimmed) return "";
  return trimmed.charAt(0).toUpperCase() + trimmed.slice(1) + (/[.?!]$/.test(trimmed) ? "" : ".");
};

// holdSentences says who holds the pull request and why. Machinist stores the
// reasons in one string, joined by "; ".
export function holdSentences(mergeState = "") {
  if (!mergeState.startsWith("held: ")) return [];
  let rest = mergeState.slice("held: ".length);
  const found = [];
  rest = rest.replace(label, (_, place, name) => {
    found.push(`The "${name}" label on ${place} holds it. Machinist does not know who added the label.`);
    return "";
  });
  const critical = marker.test(rest);
  rest = rest.replace(marker, "");
  rest = rest.replace(/Merge Confidence is (\d+)%/, (_, percent) => {
    found.push(`Merge Confidence scored it ${percent}%, too low to merge by itself.`);
    return "";
  });
  if (critical) found.push("Merge Confidence found a critical risk.");
  rest = rest.replace(/the review needs a person's decision(?::\s*|$)/, () => {
    found.push("The review asks a person to decide.");
    return "";
  });
  const other = sentence(rest.replace(/(\s*;\s*)+/g, "; "));
  if (other) found.push(other);
  return found;
}

// section is the text under a "## name" heading of a pull request.
export function section(body = "", name) {
  const lines = body.split(/\r?\n/);
  const at = lines.findIndex(line => new RegExp(`^#{1,4}\\s+${name}\\s*$`, "i").test(line));
  if (at < 0) return "";
  const rest = lines.slice(at + 1);
  const end = rest.findIndex(line => /^#{1,4}\s/.test(line));
  return rest.slice(0, end < 0 ? rest.length : end).join("\n").replace(/<!--[\s\S]*?-->/g, "").trim();
}

// summaryText is what the pull request says changes: its Summary, or else its
// text without the sections shown elsewhere.
export function summaryText(body = "") {
  const summary = section(body, "Summary");
  if (summary) return summary;
  let skipped = false;
  return body.replace(/<!--[\s\S]*?-->/g, "").split(/\r?\n/).filter(line => {
    if (/^#{1,4}\s/.test(line)) skipped = /^#{1,4}\s+(merge confidence|review|not checked)\s*$/i.test(line);
    return !skipped;
  }).join("\n").trim();
}

// ownerQuestion is the open question a pull request's text asks its owner,
// with the choices it offers, or null.
export function ownerQuestion(body = "") {
  const lines = body.split(/\r?\n/);
  const asked = lines.find(line => /question for the owner:/i.test(line));
  const needed = lines.find(line => /^[\s>*-]*(\*\*)?(product )?decision needed\b/i.test(line));
  let text = asked ? asked.slice(asked.search(/question for the owner:/i) + "question for the owner:".length)
    : needed?.replace(/^[\s>*-]*(\*\*)?(product )?decision needed[^:]*:(\*\*)?/i, "");
  text = text?.replace(/\*\*/g, "").replace(/\s*See \*?\*?Assumptions.*$/i, "").trim();
  if (!text) return null;
  // The sentence before the question says what it is about.
  const context = asked ? asked.slice(0, asked.search(/question for the owner:/i))
    .replace(/^[\s>*-]*(\*\*)?(product )?decision needed[^:]*:/i, "").replace(/\*\*/g, "")
    .split(/(?<=[.!?])\s+/).filter(Boolean).at(-1)?.trim() || "" : "";
  const at = text.search(/\(a\)\s/i);
  if (at < 0) return { context, question: sentence(text), options: [] };
  const options = text.slice(at).split(/\(([a-h])\)\s+/i).slice(1)
    .reduce((all, part, index, parts) => index % 2 ? all : [...all, { key: part, text: parts[index + 1] }], [])
    // The last choice ends with its sentence; what follows is not a choice.
    .map((option, index, all) => ({ ...option, text: (index === all.length - 1 ? option.text.split(/\.\s+(?=[A-Z])/)[0] : option.text).replace(/[,;.]?\s*(\bor)?\s*$/, "") }));
  return { context, question: sentence(text.slice(0, at)), options };
}

// askedText is the question as the job page asks it and an answer records it.
export const askedText = open => [open.context, open.question].filter(Boolean).join(" ").replace(/^[a-z]/, first => first.toUpperCase());

// recordedText is what an answer records and is matched on: the question with
// its choices, so that new choices are a new question.
export const recordedText = open => [askedText(open), ...open.options.map(option => `(${option.key}) ${option.text}`)].join(" ");

// answerTo is what the owner last answered to exactly this question, or "". A
// question the next run left in the text is not asked again; a changed one is.
export const answerTo = (asked, answers = []) => answers.findLast(item => item.question === asked)?.answer || "";

// cardQuestion is the one line a board card asks.
export function cardQuestion(ticket, body = "", answers) {
  if (ticket.state === "waiting") return ticket.gate?.message || `Approve the ${ticket.gate?.step || "next"} step?`;
  const found = ownerQuestion(body);
  const open = found && !answerTo(recordedText(found), answers) ? found : null;
  // The card has two lines, so the question comes first.
  if (open) return [open.question, sentence(open.context.replace(/^(the )?(issue|spec|task) says (that )?/i, ""))].filter(Boolean).join(" ");
  return (ticket.pr_number ? `Merge into ${branchName(ticket)}?` : "Look at the result.");
}

// screenshots are the images in a pull request's text that GitHub itself
// hosts. Any other image stays a link, so reading a job tells no one else.
export function screenshots(body = "") {
  const urls = [...body.matchAll(/!\[[^\]]*\]\((https:\/\/[^)\s]+)[^)]*\)|<img[^>]+src="(https:\/\/[^"]+)"/g)].map(found => found[1] || found[2]);
  return [...new Set(urls)].filter(url => /^https:\/\/(github\.com\/user-attachments\/|[a-z-]+\.githubusercontent\.com\/)/.test(url));
}
