import { defineRule } from "@oxlint/plugins";
import type { ESTree } from "@oxlint/plugins";

const FORBIDDEN_SYMBOL_NAME = "shape";

function containsForbiddenSymbolName(name: string): boolean {
  return name.toLowerCase().includes(FORBIDDEN_SYMBOL_NAME);
}

/** Return whether a JSX tag name is a lowercase host element such as `<svg>` or `<shape>`. */
function isHostElementName(name: string): boolean {
  const first = name.charAt(0);
  return first !== first.toUpperCase();
}

/** Return whether a qualified name is the qualifier of an `import("module")` type. */
function isImportTypeQualifier(node: ESTree.Node): boolean {
  let current = node;
  while (current.parent !== null && current.parent.type === "TSQualifiedName") {
    current = current.parent;
  }
  return current.parent !== null && current.parent.type === "TSImportType" && current.parent.qualifier === current;
}

/**
 * Return whether an identifier's syntax marks it as spelled by something other than this module.
 *
 * Property keys, enum member names, JSX attribute names, host element names, the member after the
 * dot of a qualified type name, the external name of an import, and the path through an
 * `import("module")` type belong to the data model, library, or wire contract that owns them.
 * Every other identifier is a name this module binds or refers to, including a shorthand
 * property's value, which a rename satisfies with `key: newName`. The check is syntactic: it does
 * not resolve symbols.
 */
function isExternallyOwnedName(node: ESTree.Node): boolean {
  const parent = node.parent;
  if (parent === null) return false;

  switch (parent.type) {
    case "MemberExpression":
      // `this.#name` refers to a name the class declared, so only a public member is borrowed.
      return parent.property === node && parent.computed === false && node.type !== "PrivateIdentifier";
    case "Property":
    case "PropertyDefinition":
    case "MethodDefinition":
    case "AccessorProperty":
    case "TSAbstractPropertyDefinition":
    case "TSAbstractMethodDefinition":
    case "TSAbstractAccessorProperty":
    case "TSPropertySignature":
    case "TSMethodSignature":
      // A `#private` name is class-lexical, so it stays ours; every other key is data or contract.
      return parent.key === node && parent.computed === false && node.type !== "PrivateIdentifier";
    case "TSEnumMember":
      return parent.id === node && parent.computed !== true;
    case "TSQualifiedName":
      return parent.right === node || isImportTypeQualifier(parent);
    case "TSImportType":
      return parent.qualifier === node;
    case "ImportSpecifier":
      return parent.imported === node;
    case "ExportSpecifier": {
      const isReExport =
        parent.parent.type === "ExportNamedDeclaration" && parent.parent.source !== null;
      // A re-export's local name is the source module's external name.
      if (parent.local === node) return isReExport;
      // `exported` is the name this module publishes. Unaliased, it repeats `local`, so a local
      // export reports through `local` and a re-export reports here, once; `as` is the rename.
      return (
        !isReExport &&
        parent.local.type === "Identifier" &&
        parent.exported.type === "Identifier" &&
        parent.local.name === parent.exported.name
      );
    }
    case "JSXAttribute":
    case "JSXNamespacedName":
      return true;
    case "JSXMemberExpression":
      return parent.property === node;
    case "JSXOpeningElement":
    case "JSXClosingElement":
      return parent.name === node && node.type === "JSXIdentifier" && isHostElementName(node.name);
    default:
      return false;
  }
}

/** Ban the case-insensitive substring "shape" in TypeScript symbol names, never in string data or keys. */
export const noForbiddenTermInSymbolNamesRule = defineRule({
  meta: {
    type: "problem",
    docs: {
      description:
        'Disallow the case-insensitive substring "shape" in names that a module binds or references, leaving property keys, JSX attribute names, and external names alone.',
    },
    messages: {
      forbiddenSymbolName:
        'Rename symbol "{{name}}" for its domain role; "shape" describes structure rather than ownership.',
    },
  },
  createOnce(context) {
    const reportForbiddenSymbolName = (node: ESTree.Node & { name: string }) => {
      if (!containsForbiddenSymbolName(node.name) || isExternallyOwnedName(node)) return;
      context.report({
        node,
        messageId: "forbiddenSymbolName",
        data: { name: node.name },
      });
    };

    return {
      Identifier: reportForbiddenSymbolName,
      PrivateIdentifier: reportForbiddenSymbolName,
      JSXIdentifier: reportForbiddenSymbolName,
    };
  },
});
