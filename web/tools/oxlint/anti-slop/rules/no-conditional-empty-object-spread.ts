import { defineRule } from "@oxlint/plugins";
import type { ESTree } from "@oxlint/plugins";

/** Strip parentheses and TypeScript-only wrappers that do not change the runtime value. */
function unwrapTransparentWrappers(node: ESTree.Expression): ESTree.Expression {
  let current = node;
  while (
    current.type === "ParenthesizedExpression" ||
    current.type === "TSAsExpression" ||
    current.type === "TSSatisfiesExpression" ||
    current.type === "TSNonNullExpression" ||
    current.type === "TSTypeAssertion"
  ) {
    current = current.expression;
  }
  return current;
}

function isEmptyObjectExpression(node: ESTree.Expression): boolean {
  const unwrapped = unwrapTransparentWrappers(node);
  return unwrapped.type === "ObjectExpression" && unwrapped.properties.length === 0;
}

/** Whether some branch of the (possibly chained) conditional yields an empty object. */
function isConditionalEmptyObjectSpread(node: ESTree.Expression): boolean {
  const conditional = unwrapTransparentWrappers(node);
  if (conditional.type !== "ConditionalExpression") return false;
  return [conditional.consequent, conditional.alternate].some(
    (branch) => isEmptyObjectExpression(branch) || isConditionalEmptyObjectSpread(branch),
  );
}

/** Ban conditional empty-object spreads without changing their omission semantics. */
export const noConditionalEmptyObjectSpreadRule = defineRule({
  meta: {
    type: "suggestion",
    docs: {
      description:
        "Disallow object spreads that conditionally spread an empty object to omit fields.",
    },
    messages: {
      avoid:
        "This conditional spread hides property omission behind an empty object. Build the object in separate statements and add the property only when present.",
    },
  },
  createOnce(context) {
    return {
      SpreadElement(node) {
        if (node.parent.type !== "ObjectExpression") return;

        if (isConditionalEmptyObjectSpread(node.argument)) {
          context.report({ node, messageId: "avoid" });
        }
      },
    };
  },
});
