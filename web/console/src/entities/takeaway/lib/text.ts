/**
 * The text rules of a takeaway (domain.Takeaway.validateText), checked
 * before the write so the dialog can say what is wrong; the server checks
 * them again. Trigger and recommendation are one line each: they are put
 * into prompts as one line.
 */
export const MIN_TAKEAWAY_LINE = 8;
export const MAX_TAKEAWAY_LINE = 300;
export const MIN_TAKEAWAY_CONTENT = 4;
export const MAX_TAKEAWAY_BODY = 2000;

/** The editable text of a takeaway. */
export interface TakeawayText {
  trigger: string;
  recommendation: string;
  body: string;
}

export type LineProblem = "length" | "characters" | "content";
export type BodyProblem = "length" | "characters";

export interface TakeawayTextProblems {
  trigger?: LineProblem;
  recommendation?: LineProblem;
  body?: BodyProblem;
}

/** Controls, format characters (bidi, zero-width, soft hyphen) and line or paragraph separators. */
const HIDDEN = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u;
const HIDDEN_IN_BODY = /[\p{Cf}\p{Zl}\p{Zp}]|(?![\n\t])\p{Cc}/u;
/** Letters and decimal digits, as the server counts them (unicode.IsLetter, unicode.IsDigit). */
const CONTENT = /[\p{L}\p{Nd}]/gu;

const codePoints = (text: string): number => [...text].length;

/** The text as the server stores it: lines trimmed, the body trimmed with CRLF folded to LF. */
export function normalizeTakeawayText(text: TakeawayText): TakeawayText {
  return { trigger: text.trigger.trim(), recommendation: text.recommendation.trim(), body: text.body.replace(/\r\n/g, "\n").trim() };
}

function lineProblem(line: string): LineProblem | undefined {
  if (HIDDEN.test(line)) return "characters";
  const length = codePoints(line);
  if (length < MIN_TAKEAWAY_LINE || length > MAX_TAKEAWAY_LINE) return "length";
  return (line.match(CONTENT)?.length ?? 0) < MIN_TAKEAWAY_CONTENT ? "content" : undefined;
}

/** What is wrong with the text, field by field (after normalisation); empty when it may be sent. */
export function takeawayTextProblems(text: TakeawayText): TakeawayTextProblems {
  const { trigger, recommendation, body } = normalizeTakeawayText(text);
  const problems: TakeawayTextProblems = {};
  const triggerProblem = lineProblem(trigger);
  const recommendationProblem = lineProblem(recommendation);
  if (triggerProblem) problems.trigger = triggerProblem;
  if (recommendationProblem) problems.recommendation = recommendationProblem;
  if (HIDDEN_IN_BODY.test(body)) problems.body = "characters";
  else if (codePoints(body) > MAX_TAKEAWAY_BODY) problems.body = "length";
  return problems;
}
