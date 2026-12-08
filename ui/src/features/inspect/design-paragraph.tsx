// The document editor inserts ordinary Markdown links to known design files.
import React, { useEffect, useId, useRef, useState } from "react";
import { Textarea } from "../../ui";

interface DocumentReference {
  title: string;
  destination: string;
}

/** DesignParagraph edits the chosen prose and previews its Markdown formatting. */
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
  const [active, setActive] = useState(0);
  const [dismissed, setDismissed] = useState<number>();
  const reference = /(?:^|\s)@([^@\n]*)$/.exec(words.slice(0, caret));
  const mark = reference === null ? undefined : caret - reference[1].length - 1;
  const query = reference?.[1].toLowerCase().trim();
  const choices = disabled || query === undefined || dismissed === mark ? [] :
    references.filter(({ title }) => title.toLowerCase().includes(query)).slice(0, 8);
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
    const link = `[${choice.title}](${choice.destination})`;
    const cursor = mark + link.length;
    onChange(words.slice(0, mark) + link + words.slice(caret));
    setCaret(cursor);
    setActive(0);
    window.requestAnimationFrame(() => {
      field.current?.focus();
      field.current?.setSelectionRange(cursor, cursor);
    });
  }

  return <div className="document-paragraph-editor" onBlur={(event) => {
    if (!(event.relatedTarget instanceof Node) || !event.currentTarget.contains(event.relatedTarget)) onDone();
  }}>
    <Textarea ref={field} aria-label={label} value={words} readOnly={disabled} rows={Math.max(3, words.split("\n").length)}
      aria-controls={choices.length === 0 ? undefined : id}
      aria-activedescendant={selected < 0 ? undefined : id + "-" + selected}
      onChange={(event) => {
        setCaret(event.currentTarget.selectionStart);
        setActive(0);
        setDismissed(undefined);
        onChange(event.currentTarget.value);
      }}
      onSelect={(event) => setCaret(event.currentTarget.selectionStart)}
      onKeyDown={(event) => {
        if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
          event.preventDefault();
          onDone();
          return;
        }
        if (selected < 0) return;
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
    {choices.length === 0 ? null : (
      <ul id={id} className="document-references" role="listbox" aria-label="Link to design">
        {choices.map((choice, index) => <li key={choice.destination} id={id + "-" + index} role="option"
          aria-selected={selected === index} onMouseDown={(event) => event.preventDefault()}
          onClick={() => insert(choice)}>{choice.title}</li>)}
      </ul>
    )}
    {/(?:\*\*|\x60|\]\()/.test(words) ? preview : null}
    <small className="document-edit-shortcut">
      Saved as a pending update when you finish editing (or press {navigator.platform.startsWith("Mac") ? "⌘↵" : "Ctrl+Enter"}).
    </small>
  </div>;
}
