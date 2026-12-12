import { describe, expect, it } from "vitest";
import { enqueueFeedback, type FeedbackMessage } from "./Feedback";
import { EMPTY_OFFSET_LIST, appendPage } from "./LoadMore";

const shown = (messages: FeedbackMessage[]) => messages.map((message) => message.id);

describe("enqueueFeedback", () => {
  it("dedupes the same text, variant and callbacks", () => {
    const first = enqueueFeedback([], { text: "Saved", variant: "success" }, 1);
    const again = enqueueFeedback(first.messages, { text: "Saved", variant: "success" }, 2);
    expect(again.id).toBe(1);
    expect(shown(again.messages)).toEqual([1]);
  });

  it("shows at most four messages, dropping the oldest", () => {
    let messages: FeedbackMessage[] = [];
    for (let id = 1; id <= 5; id += 1) messages = enqueueFeedback(messages, { text: `m${id}`, variant: "error" }, id).messages;
    expect(shown(messages)).toEqual([2, 3, 4, 5]);
  });
});

describe("appendPage (limit + offset)", () => {
  it("advances the offset by the rows loaded", () => {
    const first = appendPage(EMPTY_OFFSET_LIST, { items: [1, 2] }, 2);
    expect(first).toEqual({ items: [1, 2], offset: 2, hasMore: true });
    const last = appendPage(first, { items: [3] }, 2);
    expect(last).toEqual({ items: [1, 2, 3], offset: 3, hasMore: false });
  });

  it("has more while a page comes back full", () => {
    expect(appendPage(EMPTY_OFFSET_LIST, { items: new Array(50).fill(0) }, 50).hasMore).toBe(true);
    expect(appendPage(EMPTY_OFFSET_LIST, { items: new Array(49).fill(0) }, 50).hasMore).toBe(false);
    expect(appendPage(EMPTY_OFFSET_LIST, { items: [] }, 50)).toEqual({ items: [], offset: 0, hasMore: false });
  });

  it("uses total when the response has one", () => {
    expect(appendPage(EMPTY_OFFSET_LIST, { items: [1, 2], total: 2 }, 2).hasMore).toBe(false);
    expect(appendPage(EMPTY_OFFSET_LIST, { items: [1], total: 5 }, 2).hasMore).toBe(true);
  });
});
