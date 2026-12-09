import { defineRule } from "@oxlint/plugins";
import type { ESTree } from "@oxlint/plugins";

import {
  containsUnknownType,
  functionParameterBindingName,
  functionParameterTypeAnnotation,
} from "../shared/function-parameters.ts";
type ParameterOwner =
  | ESTree.ArrowFunctionExpression
  | ESTree.Function
  | ESTree.TSCallSignatureDeclaration
  | ESTree.TSConstructSignatureDeclaration
  | ESTree.TSConstructorType
  | ESTree.TSFunctionType
  | ESTree.TSMethodSignature;

function isTypePredicateSubject(owner: ParameterOwner, parameterName: string): boolean {
  const predicate = owner.returnType?.typeAnnotation;
  return (
    predicate?.type === "TSTypePredicate" &&
    predicate.parameterName.type === "Identifier" &&
    predicate.parameterName.name === parameterName
  );
}

function listedDecoders(option: unknown): Set<string> {
  const names = new Set<string>();
  if (typeof option !== "object" || option === null || Array.isArray(option)) return names;
  if (!("decoders" in option) || !Array.isArray(option.decoders)) return names;
  for (const name of option.decoders) {
    if (typeof name === "string") names.add(name);
  }
  return names;
}

function propertyKeyName(key: ESTree.PropertyKey, computed: boolean): string | null {
  if (key.type === "Identifier") return computed ? null : key.name;
  if (key.type === "Literal" && typeof key.value === "string") return key.value;
  return null;
}

/** The variable or member a function type annotates, which names the function it describes. */
function annotatedName(node: ESTree.TSFunctionType): string | null {
  const annotation = node.parent;
  if (annotation.type !== "TSTypeAnnotation") return null;
  const owner = annotation.parent;
  if (owner.type === "Identifier") {
    return owner.parent.type === "VariableDeclarator" && owner.parent.id === owner
      ? owner.name
      : null;
  }
  if (owner.type === "TSPropertySignature" || owner.type === "PropertyDefinition") {
    return propertyKeyName(owner.key, owner.computed);
  }
  return null;
}

/** The variable or member a function-like is assigned to, which names it. */
function assignedName(node: ParameterOwner): string | null {
  const parent = node.parent;
  if (parent.type === "AssignmentExpression") {
    return parent.right === node && parent.left.type === "Identifier" ? parent.left.name : null;
  }
  if (parent.type === "VariableDeclarator") {
    return parent.init === node && parent.id.type === "Identifier" ? parent.id.name : null;
  }
  if (
    parent.type === "Property" ||
    parent.type === "MethodDefinition" ||
    parent.type === "PropertyDefinition"
  ) {
    return parent.value === node ? propertyKeyName(parent.key, parent.computed) : null;
  }
  return null;
}

/**
 * The names a function-like is declared under: its own identifier, the variable or member it is
 * assigned to, or the variable or member its function type annotates. A named function expression
 * assigned to a variable answers to both.
 */
function ownNames(node: ParameterOwner): string[] {
  if (node.type === "TSMethodSignature") return nonNull([propertyKeyName(node.key, node.computed)]);
  if (node.type === "TSFunctionType") return nonNull([annotatedName(node)]);
  return nonNull(["id" in node && node.id ? node.id.name : null, assignedName(node)]);
}

function nonNull(names: Array<string | null>): string[] {
  return names.filter((name): name is string => name !== null);
}

/**
 * Disallow unknown inputs except explicitly named error-cause enrichment and the functions listed
 * in `decoders`, which exist to take untrusted input and return a parsed type.
 */
export const noUnknownParametersRule = defineRule({
  meta: {
    type: "problem",
    docs: {
      description:
        "Disallow explicitly unknown function parameters except `cause`, type-predicate subjects, and functions named in `decoders`; decode unknown input at its I/O boundary instead.",
    },
    messages: {
      unknownParameter:
        "Parameter `{{parameter}}` leaves input unparsed. Accept a named domain type; run the expected schema or parser at the I/O boundary before calling this function.",
      staleDecoder:
        "`{{name}}` is listed in `decoders` for this file, but no function of that name takes an `unknown` parameter here. Remove the entry.",
    },
    schema: [
      {
        type: "object",
        properties: {
          decoders: { type: "array", items: { type: "string", minLength: 1 }, uniqueItems: true },
        },
        additionalProperties: false,
      },
    ],
    defaultOptions: [{ decoders: [] }],
  },
  createOnce(context) {
    let listed = new Set<string>();
    let used = new Set<string>();

    const checkParameters = (node: ParameterOwner) => {
      const listedNames = listed.size > 0 ? ownNames(node).filter((name) => listed.has(name)) : [];
      for (const parameter of node.params) {
        const annotation = functionParameterTypeAnnotation(parameter);
        if (annotation === null || annotation === undefined) continue;
        if (!containsUnknownType(annotation.typeAnnotation)) continue;
        const name = functionParameterBindingName(parameter, context.sourceCode);
        if (name === "cause" || isTypePredicateSubject(node, name)) continue;
        if (listedNames.length > 0) {
          for (const listedName of listedNames) used.add(listedName);
          continue;
        }
        context.report({
          node: annotation.typeAnnotation,
          messageId: "unknownParameter",
          data: { parameter: name },
        });
      }
    };

    return {
      before() {
        listed = listedDecoders(context.options[0]);
        used = new Set();
      },
      after() {
        for (const name of listed) {
          if (used.has(name)) continue;
          context.report({
            node: context.sourceCode.ast,
            messageId: "staleDecoder",
            data: { name },
          });
        }
      },
      ArrowFunctionExpression: checkParameters,
      FunctionDeclaration: checkParameters,
      FunctionExpression: checkParameters,
      TSCallSignatureDeclaration: checkParameters,
      TSConstructSignatureDeclaration: checkParameters,
      TSConstructorType: checkParameters,
      TSDeclareFunction: checkParameters,
      TSEmptyBodyFunctionExpression: checkParameters,
      TSFunctionType: checkParameters,
      TSMethodSignature: checkParameters,
    };
  },
});
