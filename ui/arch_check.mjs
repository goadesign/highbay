// Reject architecture drift before embedding the browser workspace.
import fs from "node:fs";
import path from "node:path";
import postcss from "postcss";
import ts from "typescript";

const controls = new Set(["button", "select", "input", "textarea", "dialog", "svg", "main"]);
const maxStylesheetLines = 750;
const maxTypeScriptLines = 1000;
const colorLiteral = /#[\da-f]{3,8}\b|\b(?:rgba?|hsla?|oklch)\(/i;
const designTabInsetLiteral = /clamp\(\s*16px\s*,\s*3vw\s*,\s*40px\s*\)/;
const scriptColor = /^\s*(?:#[\da-f]{3,8}\s*$|(?:rgba?|hsla?|oklch)\()/i;
const retiredWorkspaceID = /\bhighbay-checkpoint-[\w-]+/;
const copyAttributes = new Set(["alt", "aria-description", "aria-label", "description", "label", "placeholder", "title"]);
// Attributes that decide whether a button acts. Button's availability and busy
// props, or actionControl, own the mapping from an action's availability; a
// comparison with "available" or "reconnecting" here spells it out again.
const actionAttributes = new Set(["aria-busy", "aria-disabled", "disabled", "onClick"]);
const mappedAvailability = new Set(["available", "reconnecting"]);
const retiredRequestCopy = [
  /(?:^|\s)agreements\b(?!-)/i,
  /\bagreement titles?\b/i,
  /\b(?:your|new|saved|submitted|original) brief\b/i,
  /^(?:brief|new change|all changes|change stages|plan next change|untitled change|unreadable changes)$/i,
  /\b(?:read this change|changes? could not be read|set this change aside)\b/i,
];

// A person can undo discarding a draft, so a discard label belongs to
// DiscardButton. These files discard without it, and why.
const discardLabel = /^(?:Discard|Delete saved)\b/;
const discardsWithoutUndo = new Map([
  ["ui/discarded-draft.tsx", "owns DiscardButton"],
  ["features/project/migration-panel.tsx", "Work keeps the discarded cleanup and can reopen it"],
  ["features/project/test-repair-panel.tsx", "Work keeps the discarded repair and can reopen it"],
  ["features/proposal/proposal-decline.tsx", "its dialog asks first, and Highbay keeps the proposal"],
  // Remove each of these when its discard gets Undo.
  ["features/agents/activity-reply-recovery.tsx", "Activity has no Undo yet"],
  ["features/inspect/inspect-view.tsx", "the diagram has no Undo yet"],
  ["features/proposal/proposal-dependency-review.tsx", "unconfirmed requests have no Undo yet"],
  ["ui/design-review.tsx", "unconfirmed requests have no Undo yet"],
  ["ui/saved-verification-reply.tsx", "saved verification replies have no Undo yet"],
]);

// checkWorkspaceArchitecture checks source imports and styles against the browser guide.
export function checkWorkspaceArchitecture(directory, shell) {
  const sourceDirectory = path.join(directory, "src");
  const errors = [];
  const classesUsed = new Set();
  const classesDefined = new Set();
  const classOwners = new Map();
  const tokensDefined = new Set();
  const tokensUsed = [];
  const stylesheets = new Set();
  let indexImports = null;
  const docs = fs.readFileSync(path.join(directory, "AGENTS.md"), "utf8");
  for (const match of shell.matchAll(/\bclass="([^"]+)"/g)) {
    addClasses(classesUsed, match[1]);
  }
  if (retiredWorkspaceID.test(shell)) errors.push("Page shell: use a highbay-workspace- ID");

  const entries = fs.readdirSync(sourceDirectory, { recursive: true, withFileTypes: true })
    .sort((left, right) => path.join(left.parentPath, left.name).localeCompare(path.join(right.parentPath, right.name)));
  for (const [parent, children] of Map.groupBy(entries, (entry) => entry.parentPath)) {
    if (parent !== sourceDirectory && children.length === 1 && children[0].isDirectory()) {
      errors.push(`${path.relative(sourceDirectory, parent)}: remove the wrapper around ${children[0].name}`);
    }
  }
  for (const entry of entries) {
    if (!entry.isFile()) continue;
    const file = path.join(entry.parentPath, entry.name);
    const relative = path.relative(sourceDirectory, file).split(path.sep).join("/");
    if (relative.endsWith(".css")) {
      const cssSource = fs.readFileSync(file, "utf8");
      if (path.posix.dirname(relative) === "styles" && relative !== "styles/index.css") {
        stylesheets.add(path.posix.basename(relative));
      }
      const imported = checkCSS(relative, cssSource, classesDefined, classOwners, tokensDefined, tokensUsed, errors);
      if (relative === "styles/index.css") indexImports = imported;
    } else if (/\.tsx?$/.test(relative) && relative !== "types.ts" && !relative.startsWith("model-viewer/")) {
      checkTypeScript(relative, fs.readFileSync(file, "utf8"), classesUsed, docs, errors);
    }
  }
  if (indexImports !== null && stylesheets.size > 0) {
    for (const sheet of stylesheets) {
      if (!indexImports.has(sheet)) {
        errors.push(`styles/index.css: import ./${sheet} with an explicit layer(...)`);
      }
    }
  }
  for (const name of classesUsed) {
    if (!classesDefined.has(name)) errors.push(`No stylesheet declares .${name}`);
  }
  for (const name of classesDefined) {
    if (!classesUsed.has(name)) errors.push(`No workspace element uses .${name}`);
  }
  for (const usage of tokensUsed) {
    if (!tokensDefined.has(usage.token) && !usage.token.startsWith("--radix-") && !usage.token.startsWith("--mdl-")) {
      errors.push(`${usage.file}:${usage.line}: define ${usage.token} in styles/tokens.css`);
    }
  }
  if (errors.length > 0) {
    throw new Error("Browser workspace architecture:\n" + errors.sort().join("\n"));
  }
}

// checkCSS uses parsed rules so classes in comments and values never count as selectors.
function checkCSS(file, source, classes, classOwners, tokensDefined, tokensUsed, errors) {
  if (path.posix.dirname(file) !== "styles") errors.push(`${file}: put all CSS in src/styles`);
  const lineCount = source.split("\n").length;
  if (lineCount > maxStylesheetLines) {
    errors.push(`${file}: split stylesheets before ${maxStylesheetLines} lines (${lineCount} lines)`);
  }
  const stylesheet = postcss.parse(source, { from: file });
  const layeredImports = new Set();
  if (file === "styles/index.css") {
    stylesheet.walkAtRules("import", (atRule) => {
      const match = atRule.params.match(/^["']\.\/([^"']+\.css)["']\s+layer\([\w-]+\)/);
      if (match) layeredImports.add(match[1]);
    });
  }
  stylesheet.walkRules((rule) => {
    if (retiredWorkspaceID.test(rule.selector)) {
      errors.push(`${file}:${rule.source.start.line}: use a highbay-workspace- ID`);
    }
    for (const match of rule.selector.matchAll(/\.([a-zA-Z_-][\w-]*)/g)) {
      classes.add(match[1]);
    }
    for (const selector of rule.selectors) {
      const standalone = selector.trim().match(/^\.([a-zA-Z_-][\w-]*)(?:$|[:\[>+~])/);
      if (!standalone) continue;
      const className = standalone[1];
      const owner = classOwners.get(className);
      if (owner !== undefined && owner !== file) {
        errors.push(`${file}:${rule.source.start.line}: .${className} is already owned by ${owner}`);
      } else if (owner === undefined) {
        classOwners.set(className, file);
      }
    }
    if (rule.parent?.type === "atrule" && rule.parent.name === "media") {
      const hidesCriticalBar = rule.selectors.some((sel) => /^\.(?:workspace-run|workspace-crew|workspace-nav)(?:$|[:\[])/.test(sel.trim()));
      if (hidesCriticalBar) {
        rule.walkDecls("display", (decl) => {
          if (decl.value.trim() === "none") {
            errors.push(`${file}:${decl.source.start.line}: never hide global status/recovery bar controls (${rule.selector}) in @media rules`);
          }
        });
      }
    }
  });
  if (file === "styles/tokens.css") {
    stylesheet.walkDecls((declaration) => {
      if (declaration.prop.startsWith("--")) tokensDefined.add(declaration.prop);
    });
  } else {
    stylesheet.walkDecls((declaration) => {
      if (colorLiteral.test(declaration.value)) {
        errors.push(`${file}:${declaration.source.start.line}: use a color token from tokens.css`);
      }
      if (designTabInsetLiteral.test(declaration.value)) {
        errors.push(`${file}:${declaration.source.start.line}: use var(--design-tab-inset) from tokens.css`);
      }
      for (const match of declaration.value.matchAll(/var\(\s*(--[a-zA-Z0-9_-]+)/g)) {
        tokensUsed.push({ file, line: declaration.source.start.line, token: match[1] });
      }
    });
  }
  return layeredImports;
}

// checkTypeScript verifies static copy, class names, control owners, file size, and import direction.
function checkTypeScript(file, source, classes, docs, errors) {
  const lineCount = source.split("\n").length;
  if (lineCount > maxTypeScriptLines) {
    errors.push(`${file}: split TypeScript modules before ${maxTypeScriptLines} lines (${lineCount} lines)`);
  }
  const ast = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true);
  const feature = file.match(/^features\/([^/]+)\//)?.[1];
  const report = (node, message) => {
    const { line } = ast.getLineAndCharacterOfPosition(node.getStart(ast));
    errors.push(`${file}:${line + 1}: ${message}`);
  };
  const importerIsUI = file.startsWith("ui/");
  const readsDesignDocs = /\b(?:design_docs|markdown_files)\b/.test(source);
  if (/\bdecision_answers\s*\.\s*filter\([\s\S]{0,160}\.status\b/.test(source)) {
    errors.push(`${file}: read open questions from workspace.waiting instead of filtering decision_answers by status`);
  }
  if (/\.state\s*===\s*["']needs_you["']/.test(source)) {
    errors.push(`${file}: use agent_state for a terminal block`);
  }
  const checkImport = (node, specifier) => {
    const target = path.posix.normalize(path.posix.join(path.posix.dirname(file), specifier));
    const otherFeature = target.match(/^features\/([^/]+)/)?.[1];
    if (otherFeature && ((feature && feature !== otherFeature) ||
      importerIsUI || file.startsWith("domain/"))) {
      report(node, "compose features in app.tsx");
    }
    if (!importerIsUI && target.startsWith("ui/")) {
      report(node, "import shared controls through src/ui");
    }
    const importsViewer = target === "model-viewer" || target.startsWith("model-viewer/");
    if (specifier === "@goadesign/model-viewer-font" || target.startsWith("model-viewer/model-viewer-font")) {
      if (file !== "workspace-bootstrap.tsx") {
        report(node, "turn on the diagram font once, in workspace-bootstrap.tsx");
      }
      return;
    }
    if (!importerIsUI && (importsViewer || /^(?:radix-ui(?:\/|$)|@radix-ui\/|@xterm\/|@goadesign\/model(?:[/-]|$))/.test(specifier))) {
      report(node, "access headless controls, terminals, and diagrams through src/ui");
    }
  };
  let discardLabels = 0;
  const visit = (node) => {
    if (ts.isPropertyAccessExpression(node) && /^(state|attention|first_turn_without_tools)$/.test(node.name.text) &&
      ts.isIdentifier(node.expression) && /^(agent|architect|builder|candidate|instance|matching|role|roleState|testerRole|worker)$/.test(node.expression.text)) {
      // A terminal can be active while its saved assignment is complete.
      const terminalNotice = file === "domain/roles.ts" && node.name.text === "state" &&
        ts.findAncestor(node, ts.isFunctionDeclaration)?.name?.text === "terminalActivityNotice";
      if (!terminalNotice) report(node, "use agent_state instead of raw agent observation");
    }
    const copy = authoredCopy(node);
    if (copy !== undefined && discardLabel.test(copy)) {
      discardLabels++;
      if (!discardsWithoutUndo.has(file) && !isInside(node, "DiscardButton")) {
        report(node, "discard a draft with DiscardButton, so the person can undo it");
      }
    }
    if (copy !== undefined && retiredRequestCopy.some((pattern) => pattern.test(copy))) {
      report(node, "use \"request\" for the person's work in visible copy");
    }
    if (copy !== undefined && /\b(?:Build team|Team activity)\b/i.test(copy)) {
      report(node, 'use "Build agents" or "Activity" for these labels');
    }
    if (file !== "domain/roles.ts" && copy !== undefined && /\bNeeds your input\b/i.test(copy)) {
      report(node, "use the shared \"Needs you\" label for work that requires the person to act");
    }
    if ((ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
      node.moduleSpecifier && ts.isStringLiteral(node.moduleSpecifier)) {
      checkImport(node, node.moduleSpecifier.text);
    }
    if (ts.isImportDeclaration(node) && node.importClause?.namedBindings && !node.importClause.isTypeOnly &&
      ts.isNamedImports(node.importClause.namedBindings)) {
      for (const member of node.importClause.namedBindings.elements) {
        if (member.isTypeOnly) continue;
        const name = (member.propertyName ?? member.name).text;
        if ((name === "ActivityPanel" && file !== "workspace-activity.tsx") ||
          (name === "WorkspaceActivity" && file !== "workspace-overlays.tsx")) {
          report(member, "render the activity panel only in the workspace shell");
        }
      }
    }
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) {
      const specifier = node.arguments[0];
      if (specifier && ts.isStringLiteral(specifier)) checkImport(node, specifier.text);
    }
    if (ts.isCallExpression(node) && file !== "ui/motion.ts") {
      const callee = node.expression;
      const property = ts.isPropertyAccessExpression(callee) ? callee.name :
        ts.isElementAccessExpression(callee) ? callee.argumentExpression : callee;
      const token = node.arguments[0];
      if ((ts.isIdentifier(property) || ts.isStringLiteralLike(property)) && property.text === "getPropertyValue" &&
          token && ts.isStringLiteralLike(token) && token.text.startsWith("--dur-")) {
        report(node, "read CSS duration tokens in milliseconds with motionDuration");
      }
    }
    if (ts.isAsExpression(node)) {
      const isConst = ts.isTypeReferenceNode(node.type) && node.type.typeName.getText(ast) === "const";
      const isLiteralInitializer = node.expression.kind === ts.SyntaxKind.NullKeyword ||
        (ts.isIdentifier(node.expression) && node.expression.text === "undefined") ||
        ts.isLiteralExpression(node.expression) ||
        ts.isArrayLiteralExpression(node.expression) ||
        ts.isObjectLiteralExpression(node.expression);
      if (!isConst && !isLiteralInitializer) {
        report(node, "narrow external or union values cleanly instead of using an `as` type assertion");
      }
    }
    if (ts.isStringLiteral(node) && scriptColor.test(node.text)) {
      report(node, "use a color token from tokens.css");
    }
    if (ts.isStringLiteralLike(node) && retiredWorkspaceID.test(node.text)) {
      report(node, "use a highbay-workspace- ID");
    }
    if (file === "ui/index.ts" && ts.isExportDeclaration(node)) {
      if (!node.exportClause || !ts.isNamedExports(node.exportClause)) {
        report(node, "name each exported control in the shared UI index");
      } else {
        for (const member of node.exportClause.elements) {
          if (!docs.includes("`" + member.name.text + "`")) {
            report(member, `document ${member.name.text} in ui/AGENTS.md`);
          }
        }
      }
    }
    if (ts.isCallExpression(node) && ts.isIdentifier(node.expression) &&
      node.expression.text === "renderMessageMarkdown" && readsDesignDocs &&
      file !== "ui/design-markdown.tsx" && node.arguments.length < 2) {
      report(node, "use DesignMarkdown or createDesignMarkdownResolvers from src/ui for design documents");
    }
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node.tagName.getText(ast);
      if (tag === "select") report(node, "use Radix Select in src/ui instead of native <select>");
      else if (tag === "details") report(node, "show content directly or link to its own view instead of <details>");
      else if (feature && controls.has(tag)) report(node, `render ${tag} through a shared control`);
      let hasClassName = false;
      let isFileInput = false;
      for (const attribute of node.attributes.properties) {
        if (!ts.isJsxAttribute(attribute)) continue;
        const name = attribute.name.getText(ast);
        if (name === "type" && attribute.initializer && ts.isStringLiteral(attribute.initializer) &&
          attribute.initializer.text === "file") {
          isFileInput = true;
        }
        if (name === "style" && feature) report(attribute, "use a layout or a typed variant instead of inline styles");
        if (actionAttributes.has(name) && attribute.initializer && mapsAvailability(attribute.initializer)) {
          report(attribute, "pass availability to Button, or spread actionControl, instead of mapping action availability");
        }
        if (name !== "className") continue;
        hasClassName = true;
        if (feature && /^[A-Z]/.test(tag)) report(attribute, "choose a typed variant instead of passing classes to a component");
        if (attribute.initializer && ts.isStringLiteral(attribute.initializer)) {
          addClasses(classes, attribute.initializer.text);
        } else {
          report(attribute, "use a static class with data attributes for its variants");
        }
      }
      if (!feature && !hasClassName && (tag === "textarea" || tag === "button" || (tag === "input" && !isFileInput))) {
        report(node, `declare a static className on shared ${tag} controls`);
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(ast);
  if (discardsWithoutUndo.has(file) && discardLabels === 0) {
    errors.push(`${file}: remove this file from discardsWithoutUndo in arch_check.mjs`);
  }
}

// isInside reports whether a node belongs to the children of the named component.
function isInside(node, component) {
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if (ts.isJsxElement(parent) && parent.openingElement.tagName.getText() === component) return true;
  }
  return false;
}

// mapsAvailability reports whether an expression compares a value with an
// action availability that only Button's mapping may read: "available" or
// "reconnecting". A lasting "unavailable" check stays a valid local reason.
function mapsAvailability(node) {
  if (ts.isBinaryExpression(node) && [
    ts.SyntaxKind.EqualsEqualsEqualsToken, ts.SyntaxKind.ExclamationEqualsEqualsToken,
    ts.SyntaxKind.EqualsEqualsToken, ts.SyntaxKind.ExclamationEqualsToken,
  ].includes(node.operatorToken.kind) && [node.left, node.right].some((side) =>
    ts.isStringLiteralLike(side) && mappedAvailability.has(side.text))) {
    return true;
  }
  return ts.forEachChild(node, mapsAvailability) === true;
}

// authoredCopy reads fixed prose and template fragments, skipping contract keys
// and JSX attributes used only for code or styling.
function authoredCopy(node) {
  const parent = node.parent;
  const attribute = parent && ts.isJsxExpression(parent) ? parent.parent : parent;
  if (attribute && ts.isJsxAttribute(attribute) && !copyAttributes.has(attribute.name.getText())) {
    return undefined;
  }
  if (ts.isJsxText(node)) return node.text.replace(/\s+/g, " ").trim();
  if (ts.isTemplateExpression(node)) {
    return [node.head.text, ...node.templateSpans.map(({ literal }) => literal.text)]
      .join(" ").replace(/\s+/g, " ").trim();
  }
  if (!ts.isStringLiteralLike(node)) return undefined;
  if (ts.isLiteralTypeNode(parent) || ts.isImportDeclaration(parent) || ts.isExportDeclaration(parent) ||
    (ts.isPropertyAssignment(parent) && parent.name === node) ||
    (ts.isElementAccessExpression(parent) && parent.argumentExpression === node)) {
    return undefined;
  }
  return node.text.replace(/\s+/g, " ").trim();
}

// addClasses records the space-separated names in an authored class attribute.
function addClasses(classes, text) {
  for (const name of text.trim().split(/\s+/)) {
    if (name) classes.add(name);
  }
}
