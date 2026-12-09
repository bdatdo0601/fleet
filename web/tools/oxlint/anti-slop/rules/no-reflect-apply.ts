import { defineRule } from "@oxlint/plugins";
import type { ESTree, SourceCode } from "@oxlint/plugins";

import { isProxyForwarding } from "../shared/proxy-forwarding.ts";
import { isGlobalReflectMethodCall } from "../shared/reflect-method.ts";
import { resolveVariable } from "../shared/scope.ts";

const TEST_FILE = /\.(?:test|spec)\.[cm]?[jt]sx?$/;
const MALFORMED_INPUT_HELPER = /(?:^|\/)invoke-with-malformed-input\.mjs$/;

function isHelperPath(node: ESTree.Node | null | undefined): node is ESTree.Node {
  return (
    node?.type === "Literal" && typeof node.value === "string" &&
    MALFORMED_INPUT_HELPER.test(node.value)
  );
}

function memberHasName(node: ESTree.MemberExpression, name: string): boolean {
  return node.computed
    ? node.property.type === "Literal" && node.property.value === name
    : node.property.type === "Identifier" && node.property.name === name;
}

function isNodeCreateRequireCall(sourceCode: SourceCode, call: ESTree.CallExpression): boolean {
  const { callee } = call;
  const member = callee.type === "MemberExpression" && memberHasName(callee, "createRequire");
  const binding = member ? callee.object : callee;
  if (binding.type !== "Identifier") return false;
  const variable = resolveVariable(sourceCode, binding);
  return variable?.defs.some((definition) => {
    if (definition.type !== "ImportBinding" || definition.parent?.type !== "ImportDeclaration") {
      return false;
    }
    const source = definition.parent.source.value;
    if (source !== "node:module" && source !== "module") return false;
    const specifier = definition.node;
    if (member) {
      return specifier.type === "ImportNamespaceSpecifier" || specifier.type === "ImportDefaultSpecifier";
    }
    if (specifier.type !== "ImportSpecifier") return false;
    const imported = specifier.imported;
    return (imported.type === "Identifier" ? imported.name : imported.value) === "createRequire";
  }) ?? false;
}

/** Match global CommonJS loaders and local bindings from Node's createRequire. */
function isRequireCallee(
  sourceCode: SourceCode,
  callee: ESTree.CallExpression["callee"],
): boolean {
  if (callee.type === "CallExpression") return isNodeCreateRequireCall(sourceCode, callee);
  if (callee.type === "MemberExpression") {
    return memberHasName(callee, "require") &&
      callee.object.type === "Identifier" && callee.object.name === "module" &&
      !resolveVariable(sourceCode, callee.object)?.defs.length;
  }
  if (callee.type !== "Identifier") return false;
  const variable = resolveVariable(sourceCode, callee);
  if (!variable?.defs.length) return callee.name === "require";
  if (variable.references.some((reference) => reference.isWrite() && !reference.init)) return false;
  return variable.defs.some((definition) => definition.type === "Variable" &&
    definition.node.type === "VariableDeclarator" && definition.node.id.type === "Identifier" &&
    definition.node.init?.type === "CallExpression" &&
    isNodeCreateRequireCall(sourceCode, definition.node.init));
}

/** Keep reflective invocation limited to actual Proxy forwarding and negative test fixtures. */
export const noReflectApplyRule = defineRule({
  meta: {
    type: "problem",
    docs: {
      description:
        "Disallow Reflect.apply; call typed functions directly or model dynamic dispatch behind an interface.",
    },
    messages: {
      reflectApply:
        "Replace `Reflect.apply` with a typed function call. Model dynamic dispatch behind a named interface.",
      testHelperImport: "Only tests may load the malformed-input invocation helper.",
    },
  },
  createOnce(context) {
    function checkHelperImport(node: ESTree.Node) {
      if (!("source" in node)) return;
      const source = node.source;
      if (isHelperPath(source) && !TEST_FILE.test(context.filename)) {
        context.report({ node: source, messageId: "testHelperImport" });
      }
    }

    return {
      ImportDeclaration: checkHelperImport,
      ImportExpression: checkHelperImport,
      ExportAllDeclaration: checkHelperImport,
      ExportNamedDeclaration: checkHelperImport,
      CallExpression(node) {
        const source = node.arguments[0];
        if (
          isHelperPath(source) && !TEST_FILE.test(context.filename) &&
          isRequireCallee(context.sourceCode, node.callee)
        ) {
          context.report({ node: source, messageId: "testHelperImport" });
        }
        if (node.callee.type === "Super" || node.callee.type === "V8IntrinsicExpression") return;
        if (
          isGlobalReflectMethodCall(context.sourceCode, node.callee, "apply") &&
          !isProxyForwarding(context.sourceCode, node, "apply")
        ) {
          context.report({ node, messageId: "reflectApply" });
        }
      },
    };
  },
});
