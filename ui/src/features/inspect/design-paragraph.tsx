// The document editor inserts real design @symbol references and Markdown links.
import React, { useEffect, useId, useRef, useState } from "react";
import { Button, Textarea } from "../../ui";

export interface DocumentReference {
  title: string;
  kind: string;
  insertText: string;
}

/** DesignParagraph edits the chosen prose and previews its formatted Markdown. */
export function DesignParagraph({ words, references, preview, disabled, onChange, onDone, label = "Edit paragraph" }: {
  words: string;
  references: DocumentReference[];
  preview: React.ReactNode;
  disabled: boolean;
  onChange: (words: string) => void;
  onDone: () => void;
  label?: string;
}) {
  const field = useRef<HTMLTextAreaElement | null>(null);
  const id = useId();
  const [caret, setCaret] = useState(words.length);
  const [selectionEnd, setSelectionEnd] = useState(words.length);
  const [active, setActive] = useState(0);
  const [dismissed, setDismissed] = useState<number>();
  const selectedWords = words.slice(caret, selectionEnd);
  const reference = /(?:^|\s)@([^@\n]*)$/.exec(words.slice(0, caret));
  const mark = reference === null ? undefined : caret - reference[1].length - 1;
  const query = reference?.[1].toLowerCase().trim();
  const choices = disabled || caret !== selectionEnd || query === undefined || dismissed === mark ? [] :
    references.filter(({ title, kind, insertText }) =>
      title.toLowerCase().includes(query) || kind.toLowerCase().includes(query) || insertText.toLowerCase().includes(query),
    ).slice(0, 8);
  const selected = Math.min(active, choices.length - 1);

  useEffect(() => {
    const input = field.current;
    if (input === null) return;
    input.focus();
    input.setSelectionRange(input.value.length, input.value.length);
  }, []);

  useEffect(() => {
    if (selected >= 0) document.getElementById(id + "-" + selected)?.scrollIntoView({ block: "nearest" });
  }, [id, selected]);

  function insert(choice: DocumentReference) {
    if (mark === undefined) return;
    const cursor = mark + choice.insertText.length;
    onChange(words.slice(0, mark) + choice.insertText + words.slice(caret));
    setCaret(cursor);
    setSelectionEnd(cursor);
    setActive(0);
    window.requestAnimationFrame(() => {
      field.current?.focus();
      field.current?.setSelectionRange(cursor, cursor);
    });
  }

  function formatSelection(format: "bold" | "code" | "link") {
    // Markdown emphasis needs to touch the text it formats. Keep the exact
    // spaces or line breaks selected around it on the outside.
    const chosen = selectedWords.trim();
    if (chosen === "") return;
    const from = caret + selectedWords.indexOf(chosen);
    const to = from + chosen.length;
    let formatted: string;
    let start: number;
    let end: number;
    if (format === "link") {
      const label = chosen.replaceAll("\\", "\\\\").replaceAll("[", "\\[").replaceAll("]", "\\]");
      const target = "https://";
      formatted = `[${label}](${target})`;
      start = from + label.length + 3;
      end = start + target.length;
    } else {
      const fences = chosen.match(/`+/g) ?? [];
      const ticks = "`".repeat(fences.reduce((longest, run) => Math.max(longest, run.length), 0) + 1);
      const marker = format === "bold" ? "**" : ticks;
      const pad = format === "code" && (chosen.startsWith("`") || chosen.endsWith("`")) ? " " : "";
      formatted = marker + pad + chosen + pad + marker;
      start = from + marker.length + pad.length;
      end = start + chosen.length;
    }
    onChange(words.slice(0, from) + formatted + words.slice(to));
    setCaret(start);
    setSelectionEnd(end);
    window.requestAnimationFrame(() => {
      field.current?.focus();
      field.current?.setSelectionRange(start, end);
    });
  }

  const hasFormatting = /(?:\*|_|`|\]\(|@(?:service|method|flow|event|client):|^#{1,6}\s|^[-*+]\s|^\d+\.\s)/m.test(words);

  return (
    <div className="document-paragraph-editor" onBlur={(event) => {
      if (!(event.relatedTarget instanceof Node) || !event.currentTarget.contains(event.relatedTarget)) onDone();
    }}>
      <Textarea ref={field} aria-label={label} value={words} readOnly={disabled} rows={Math.max(3, words.split("\n").length)}
        aria-controls={choices.length === 0 ? undefined : id}
        aria-activedescendant={selected < 0 ? undefined : id + "-" + selected}
        onChange={(event) => {
          setCaret(event.currentTarget.selectionStart);
          setSelectionEnd(event.currentTarget.selectionEnd);
          setActive(0);
          setDismissed(undefined);
          onChange(event.currentTarget.value);
        }}
        onSelect={(event) => {
          setCaret(event.currentTarget.selectionStart);
          setSelectionEnd(event.currentTarget.selectionEnd);
        }}
        onKeyDown={(event) => {
          if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
            event.preventDefault();
            onDone();
            return;
          }
          if (selected < 0) {
            if (event.key === "Escape") {
              event.preventDefault();
              onDone();
            }
            return;
          }
          if (event.key === "ArrowDown" || event.key === "ArrowUp") {
            event.preventDefault();
            setActive((selected + (event.key === "ArrowDown" ? 1 : choices.length - 1)) % choices.length);
          } else if (event.key === "Enter") {
            event.preventDefault();
            insert(choices[selected]);
          } else if (event.key === "Escape") {
            event.preventDefault();
            setDismissed(mark);
          }
        }} />
      {!disabled && selectedWords.trim() !== "" ? (
        <div className="workspace-actions" role="group" aria-label="Format selected text" onMouseDown={(event) => event.preventDefault()}>
          <Button variant="ghost" onClick={() => formatSelection("bold")}>Bold</Button>
          <Button variant="ghost" onClick={() => formatSelection("code")}>Code</Button>
          <Button variant="ghost" onClick={() => formatSelection("link")}>Link</Button>
        </div>
      ) : null}
      {choices.length === 0 ? null : (
        <ul id={id} className="document-references" role="listbox" aria-label="Link to design">
          {choices.map((choice, index) => (
            <li key={choice.insertText} id={id + "-" + index} role="option"
              aria-selected={selected === index} onMouseDown={(event) => event.preventDefault()}
              onClick={() => insert(choice)}>
              <span>{choice.title}</span>
              <small>{choice.kind}</small>
              <kbd>↵</kbd>
            </li>
          ))}
        </ul>
      )}
      {hasFormatting ? <div className="doc-preview">{preview}</div> : null}
      <small className="document-edit-shortcut">
        Saved as a pending update when you finish editing (or press {navigator.platform.startsWith("Mac") ? "⌘↵" : "Ctrl+Enter"}).
      </small>
    </div>
  );
}
