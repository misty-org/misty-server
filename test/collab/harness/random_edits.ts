import * as Y from "yjs";

export type Random = () => number;

/** The same numbers for the same seed, so a run that fails can be repeated. */
export function seeded(seed: number): Random {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const between = (random: Random, low: number, high: number) => low + Math.floor(random() * (high - low + 1));
const pick = <T>(random: Random, items: readonly T[]): T => items[Math.floor(random() * items.length)]!;

const words = ["plan", "release", "budget", "draft", "review", "Thursday", "ünïcode", "🙂"];
const blocks = (doc: Y.Doc) => doc.getXmlFragment("body");

function paragraph(text: string): Y.XmlElement {
  const element = new Y.XmlElement("paragraph");
  element.insert(0, [new Y.XmlText(text)]);
  return element;
}

export function startRichText(doc: Y.Doc): void {
  doc.transact(() => blocks(doc).insert(0, [paragraph("First"), paragraph("Second")]));
}

/** One change of the kinds a rich text page sees: typing, deleting, formatting, and paragraphs that come and go. */
export function editRichText(doc: Y.Doc, random: Random): void {
  const body = blocks(doc);
  doc.transact(() => {
    const roll = random();
    if (body.length === 0 || roll < 0.15) {
      body.insert(between(random, 0, body.length), [paragraph(pick(random, words))]);
      return;
    }
    const at = between(random, 0, body.length - 1);
    if (roll < 0.22 && body.length > 1) {
      body.delete(at, 1);
      return;
    }
    const text = (body.get(at) as Y.XmlElement).get(0) as Y.XmlText;
    const from = between(random, 0, text.length);
    const span = between(random, 0, Math.min(6, text.length - from));
    if (roll < 0.7 || span === 0) text.insert(from, `${pick(random, words)} `);
    else if (roll < 0.85) text.delete(from, span);
    else text.format(from, span, { bold: random() < 0.5 ? true : null });
  });
}

export const richTextOf = (doc: Y.Doc): string => blocks(doc).toString();
