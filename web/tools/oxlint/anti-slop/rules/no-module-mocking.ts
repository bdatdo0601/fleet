import { defineRule } from "@oxlint/plugins";

import { resolveVariable } from "../shared/scope.ts";

import type { ESTree, SourceCode } from "@oxlint/plugins";

const moduleMockMethods = new Set(["doMock", "mock", "unstable_mockModule"]);

function importedName(node: ESTree.Node): string | null {
  if (node.type !== "ImportSpecifier") return null;
  return node.imported.type === "Identifier" ? node.imported.name : node.imported.value;
}

function isTestFrameworkObject(
  sourceCode: SourceCode,
  expression: ESTree.Expression,
): expression is ESTree.IdentifierReference {
  if (expression.type !== "Identifier") return false;
  if (
    (expression.name === "vi" || expression.name === "jest") &&
    sourceCode.isGlobalReference(expression)
  ) {
    return true;
  }

  const variable = resolveVariable(sourceCode, expression);
  if (variable === null || variable.defs.length === 0) {
    return expression.name === "vi" || expression.name === "jest";
  }
  return variable.defs.some((definition) => {
    if (definition.type !== "ImportBinding" || definition.parent?.type !== "ImportDeclaration") {
      return false;
    }
    const source = definition.parent.source.value;
    const name = importedName(definition.node);
    return (source === "vitest" && name === "vi") || (source === "@jest/globals" && name === "jest");
  });
}

function frameworkMethod(sourceCode: SourceCode, callee: ESTree.Expression): string | null {
  if (!("property" in callee) || !("object" in callee) || !("computed" in callee)) return null;
  if (!isTestFrameworkObject(sourceCode, callee.object)) return null;
  const property = callee.property;
  if (callee.computed) {
    return property.type === "Literal" && typeof property.value === "string"
      ? property.value
      : null;
  }
  return property.type === "Identifier" ? property.name : null;
}

function isNamespaceImportBinding(sourceCode: SourceCode, expression: ESTree.Node): boolean {
  if (expression.type !== "Identifier") return false;
  const variable = resolveVariable(sourceCode, expression);
  if (variable === null) return false;
  return variable.defs.some(
    (definition) =>
      definition.type === "ImportBinding" && definition.node.type === "ImportNamespaceSpecifier",
  );
}

function isModuleNamespace(sourceCode: SourceCode, argument: ESTree.Node): boolean {
  if (argument.type === "Identifier") return isNamespaceImportBinding(sourceCode, argument);
  if (argument.type !== "MemberExpression" || argument.computed) return false;
  return (
    argument.property.type === "Identifier" &&
    argument.property.name === "default" &&
    isNamespaceImportBinding(sourceCode, argument.object)
  );
}

function propertyKeyName(property: ESTree.ObjectProperty): string | null {
  if (property.computed) return null;
  if (property.key.type === "Identifier") return property.key.name;
  return property.key.type === "Literal" && typeof property.key.value === "string"
    ? property.key.value
    : null;
}

/** True for the `{ spy: true }` options object, which keeps the original implementation. */
function isSpyModeCall(node: ESTree.CallExpression): boolean {
  const options = node.arguments[1];
  if (node.arguments.length !== 2 || options?.type !== "ObjectExpression") return false;
  const [only] = options.properties;
  return (
    options.properties.length === 1 &&
    only?.type === "Property" &&
    propertyKeyName(only) === "spy" &&
    only.value.type === "Literal" &&
    only.value.value === true
  );
}

function allowsSpyMode(option: unknown): boolean {
  return (
    typeof option === "object" &&
    option !== null &&
    !Array.isArray(option) &&
    "allowSpyMode" in option &&
    option.allowSpyMode === true
  );
}

/** Ban test framework module mocking in favor of real dependency seams. */
export const noModuleMockingRule = defineRule({
  meta: {
    type: "problem",
    docs: {
      description:
        "Disallow Vitest and Jest module mocking, module namespace spies, and module registry resets; tests must replace dependencies through real interfaces.",
    },
    messages: {
      moduleMock:
        "Replace module mocking with dependency injection through a real interface, service layer, or faithful test implementation.",
      namespaceSpy:
        "Spying on a module namespace patches the module's exports. Inject the dependency through a real interface, or observe calls with `vi.mock(path, { spy: true })`.",
      resetModules:
        "Resetting the module registry exists to re-import a module under a different mock or environment. Make the module's inputs injectable instead.",
    },
    schema: [
      {
        type: "object",
        properties: {
          allowSpyMode: { type: "boolean" },
        },
        additionalProperties: false,
      },
    ],
    defaultOptions: [{ allowSpyMode: false }],
  },
  createOnce(context) {
    return {
      CallExpression(node) {
        if (node.callee.type === "Super" || node.callee.type === "V8IntrinsicExpression") return;
        const method = frameworkMethod(context.sourceCode, node.callee);
        if (method === null) return;
        if (moduleMockMethods.has(method)) {
          if (allowsSpyMode(context.options?.[0]) && isSpyModeCall(node)) return;
          context.report({ node, messageId: "moduleMock" });
        } else if (method === "resetModules") {
          context.report({ node, messageId: "resetModules" });
        } else if (
          method === "spyOn" &&
          node.arguments[0] !== undefined &&
          isModuleNamespace(context.sourceCode, node.arguments[0])
        ) {
          context.report({ node, messageId: "namespaceSpy" });
        }
      },
    };
  },
});
