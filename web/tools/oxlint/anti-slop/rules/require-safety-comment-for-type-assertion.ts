import { defineRule } from "@oxlint/plugins";

import type { ESTree, SourceCode } from "@oxlint/plugins";

type TypeAssertion = ESTree.TSAsExpression | ESTree.TSTypeAssertion;

const DEFAULT_SAFETY_MARKERS = ["SAFETY"] as const;

function isConstAssertion(node: TypeAssertion): boolean {
  return (
    node.typeAnnotation.type === "TSTypeReference" &&
    node.typeAnnotation.typeName.type === "Identifier" &&
    node.typeAnnotation.typeName.name === "const"
  );
}

function configuredSafetyMarkers(option: unknown): readonly string[] {
  if (typeof option !== "object" || option === null || !("markers" in option)) {
    return DEFAULT_SAFETY_MARKERS;
  }
  const configured = option.markers;
  if (!Array.isArray(configured)) return DEFAULT_SAFETY_MARKERS;
  const markers = configured.flatMap((marker) =>
    typeof marker === "string" && marker.trim().length > 0 ? [marker.trim()] : [],
  );
  return markers.length > 0 ? markers : DEFAULT_SAFETY_MARKERS;
}

function markerPattern(markers: readonly string[]): RegExp {
  const alternation = markers
    .map((marker) => marker.replaceAll(/[.*+?^${}()|[\]\\]/gu, String.raw`\$&`))
    .join("|");
  return new RegExp(
    String.raw`(?:^|[^\p{L}\p{N}_])(?:${alternation})\s*:\s*\S`,
    "u",
  );
}

const closingPunctuators = new Set([";", "}", ")", "]", ","]);

const controlFlowBodyKinds = new Set([
  "DoWhileStatement",
  "ForInStatement",
  "ForOfStatement",
  "ForStatement",
  "LabeledStatement",
  "WhileStatement",
  "WithStatement",
]);

/**
 * A node whose leading comments document everything inside it: a statement, a class member, a
 * switch case, or an enum member. Comments above an enclosing boundary never reach past it, so a
 * comment on a function, class, or block cannot waive assertions in the statements nested in it.
 */
function isCommentBoundary(node: ESTree.Node): boolean {
  const parent = node.parent;
  if (parent === null) return false;
  if (node.type === "SwitchCase" || node.type === "TSEnumMember") return true;
  switch (parent.type) {
    case "Program":
    case "BlockStatement":
    case "StaticBlock":
    case "TSModuleBlock":
    case "ClassBody":
      return true;
    case "SwitchCase":
      return parent.consequent.includes(node as ESTree.Statement);
    case "IfStatement":
      return parent.consequent === node || parent.alternate === node;
    case "ExportNamedDeclaration":
    case "ExportDefaultDeclaration":
      return parent.declaration === node;
    default:
      return controlFlowBodyKinds.has(parent.type) && "body" in parent && parent.body === node;
  }
}

function isTrailingCommentOfPreviousCode(
  sourceCode: SourceCode,
  comment: ESTree.Comment,
  owner: ESTree.Node,
): boolean {
  const previous = sourceCode.getTokenBefore(comment);
  if (previous === null) return false;
  const commentLine = sourceCode.getLocFromIndex(comment.start).line;
  if (sourceCode.getLocFromIndex(previous.end).line !== commentLine) return false;
  const introducesOwner =
    sourceCode.getLocFromIndex(owner.start).line === sourceCode.getLocFromIndex(comment.end).line;
  if (previous.type !== "Punctuator") return !introducesOwner;
  // After a finished statement or bracketed group the comment belongs to that earlier code, even
  // when the next statement starts on the same line. A comma separates list items, so a comment
  // directly before the next item introduces it; any other punctuator (an opener or operator)
  // introduces what follows.
  if (previous.value === ",") return !introducesOwner;
  return closingPunctuators.has(previous.value);
}

function hasSafetyJustificationBefore(
  sourceCode: SourceCode,
  node: ESTree.Node,
  assertion: TypeAssertion,
  pattern: RegExp,
): boolean {
  return sourceCode
    .getCommentsBefore(node)
    .some(
      (comment) =>
        comment.end <= assertion.start &&
        pattern.test(comment.value) &&
        !isTrailingCommentOfPreviousCode(sourceCode, comment, node),
    );
}

/**
 * Accept only a comment owned by the assertion's own statement: one before the assertion, before an
 * expression on the path to it, or before the nearest enclosing statement or member. Trailing
 * comments of earlier code and comments on enclosing functions or blocks do not count.
 */
function hasSafetyComment(
  sourceCode: SourceCode,
  node: TypeAssertion,
  pattern: RegExp,
): boolean {
  let current: ESTree.Node = node;
  while (true) {
    if (hasSafetyJustificationBefore(sourceCode, current, node, pattern)) return true;
    if (isCommentBoundary(current)) {
      const wrapper = current.parent;
      return (
        (wrapper.type === "ExportNamedDeclaration" ||
          wrapper.type === "ExportDefaultDeclaration") &&
        wrapper.declaration === current &&
        hasSafetyJustificationBefore(sourceCode, wrapper, node, pattern)
      );
    }
    if (current.parent.type === "Program") return false;
    current = current.parent;
  }
}

/** Require every non-const type assertion to state the invariant TypeScript cannot express. */
export const requireSafetyCommentForTypeAssertionRule = defineRule({
  meta: {
    type: "problem",
    docs: {
      description:
        "Require a nearby SAFETY comment for every TypeScript type assertion except const assertions.",
    },
    messages: {
      missingSafetyComment:
        "This type assertion has no `{{marker}}:` justification. State the checked invariant immediately before the assertion or its containing statement.",
    },
    schema: [
      {
        type: "object",
        properties: {
          markers: {
            type: "array",
            items: { type: "string", minLength: 1 },
            minItems: 1,
            uniqueItems: true,
          },
        },
        additionalProperties: false,
      },
    ],
    defaultOptions: [{ markers: ["SAFETY"] }],
  },
  createOnce(context) {
    const patterns = new Map<string, RegExp>();

    const checkAssertion = (node: TypeAssertion) => {
      if (isConstAssertion(node)) return;
      const markers = configuredSafetyMarkers(context.options?.[0]);
      const patternKey = markers.join("\u0000");
      const pattern = patterns.get(patternKey) ?? markerPattern(markers);
      patterns.set(patternKey, pattern);
      if (hasSafetyComment(context.sourceCode, node, pattern)) return;
      context.report({
        node,
        messageId: "missingSafetyComment",
        data: { marker: markers[0] ?? DEFAULT_SAFETY_MARKERS[0] },
      });
    };

    return {
      TSAsExpression: checkAssertion,
      TSTypeAssertion: checkAssertion,
    };
  },
});
