import type { ESTree, SourceCode } from "@oxlint/plugins";

import { resolveVariable } from "./scope.ts";

function enclosingFunction(node: ESTree.Node) {
  let current: ESTree.Node | null = node.parent;
  while (current !== null) {
    if (
      current.type === "FunctionExpression" ||
      current.type === "ArrowFunctionExpression" ||
      current.type === "FunctionDeclaration"
    ) {
      return current;
    }
    current = current.parent;
  }
  return null;
}

export function isProxyForwarding(
  sourceCode: SourceCode,
  call: ESTree.CallExpression,
  trap: "get" | "apply",
): boolean {
  const callback = enclosingFunction(call);
  const property = callback?.parent ?? null;
  const handler = property?.parent ?? null;
  const proxy = handler?.parent ?? null;
  if (
    (callback?.type !== "FunctionExpression" && callback?.type !== "ArrowFunctionExpression") ||
    property?.type !== "Property" ||
    property.value !== callback ||
    property.computed ||
    property.key.type !== "Identifier" ||
    property.key.name !== trap ||
    handler?.type !== "ObjectExpression" ||
    proxy?.type !== "NewExpression" ||
    proxy.callee.type !== "Identifier" ||
    proxy.callee.name !== "Proxy" ||
    !sourceCode.isGlobalReference(proxy.callee) ||
    proxy.arguments[1] !== handler
  ) {
    return false;
  }

  const trapCallback = callback;

  function matchesParameter(index: number, parameterIndex = index): boolean {
    const argument = call.arguments[index];
    const parameter = trapCallback.params[parameterIndex];
    if (argument?.type !== "Identifier" || parameter?.type !== "Identifier") return false;
    const variable = resolveVariable(sourceCode, argument);
    return variable !== null && variable.identifiers.includes(parameter) &&
      variable.references.every((reference) => !reference.isWrite());
  }

  if (!matchesParameter(0) || !matchesParameter(1)) return false;
  if (trap === "apply") return call.arguments.length === 3 && matchesParameter(2);
  return call.arguments.length === 2 ||
    (call.arguments.length === 3 && (matchesParameter(2) || matchesParameter(2, 0)));
}
