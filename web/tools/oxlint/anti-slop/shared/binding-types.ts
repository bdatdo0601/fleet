import { visibleTypeDeclaration } from "./type-alias-resolution.ts";

import type { TypeEnvironment } from "./dictionary-types.ts";
import type { ESTree } from "@oxlint/plugins";

const MAX_ALIAS_DEPTH = 8;

type BindingPattern = ESTree.ParamPattern | ESTree.BindingPattern;

function unwrapTransparent(type: ESTree.TSType): ESTree.TSType {
	let current = type;
	while (
		current.type === "TSParenthesizedType" ||
		(current.type === "TSTypeOperator" && current.operator === "readonly")
	) {
		current = current.typeAnnotation;
	}
	return current;
}

function memberName(key: ESTree.PropertyKey, computed: boolean): string | null {
	if (!computed && key.type === "Identifier") return key.name;
	if (key.type === "Literal" && (typeof key.value === "string" || typeof key.value === "number")) {
		return String(key.value);
	}
	return null;
}

/** Resolve a type to the members of the single object shape it names, or null when unknown. */
function objectMembers(
	type: ESTree.TSType,
	environment: TypeEnvironment,
	depth = 0,
): readonly ESTree.TSSignature[] | null {
	if (depth > MAX_ALIAS_DEPTH) return null;
	const unwrapped = unwrapTransparent(type);
	if (unwrapped.type === "TSTypeLiteral") return unwrapped.members;
	if (unwrapped.type !== "TSTypeReference" || unwrapped.typeName.type !== "Identifier") {
		return null;
	}
	if (unwrapped.typeArguments !== null && unwrapped.typeArguments !== undefined) return null;
	const declaration = visibleTypeDeclaration(unwrapped.typeName.name, unwrapped, environment.typeAliases);
	if (declaration?.type === "TSTypeAliasDeclaration") {
		return declaration.typeParameters === null || declaration.typeParameters === undefined
			? objectMembers(declaration.typeAnnotation, environment, depth + 1)
			: null;
	}
	return declaration?.type === "TSInterfaceDeclaration" &&
		declaration.extends.length === 0 &&
		(declaration.typeParameters?.params.length ?? 0) === 0
		? declaration.body.body
		: null;
}

function propertyType(
	members: readonly ESTree.TSSignature[],
	name: string,
): ESTree.TSType | null {
	let found: ESTree.TSType | null = null;
	for (const member of members) {
		if (member.type !== "TSPropertySignature") continue;
		if (memberName(member.key, member.computed) !== name) continue;
		// Overloaded or duplicated members have no single declared type.
		if (found !== null || member.typeAnnotation === null || member.typeAnnotation === undefined) {
			return null;
		}
		found = member.typeAnnotation.typeAnnotation;
	}
	return found;
}

function elementType(type: ESTree.TSType, index: number): ESTree.TSType | null {
	const unwrapped = unwrapTransparent(type);
	if (unwrapped.type === "TSArrayType") return unwrapped.elementType;
	if (unwrapped.type !== "TSTupleType") return null;
	const element = unwrapped.elementTypes[index];
	if (element === undefined) return null;
	// A rest or spread element before this index would shift positions.
	if (unwrapped.elementTypes.slice(0, index).some((candidate) => candidate.type === "TSRestType")) {
		return null;
	}
	if (element.type === "TSNamedTupleMember") {
		const inner = element.elementType;
		return element.optional || inner.type === "TSOptionalType" || inner.type === "TSRestType"
			? null
			: inner;
	}
	return element.type === "TSOptionalType" || element.type === "TSRestType" ? null : element;
}

/**
 * Return the declared type of one identifier inside a destructuring pattern by descending the
 * pattern and the annotation together. Resolution is by binding identity, so renames, nesting, and
 * defaults follow the real binding; anything the syntax cannot prove returns null.
 */
export function destructuredBindingType(
	pattern: BindingPattern,
	binding: ESTree.Node,
	annotation: ESTree.TSType,
	environment: TypeEnvironment,
): ESTree.TSType | null {
	if (pattern.type === "Identifier" && pattern.start === binding.start && pattern.end === binding.end) {
		return annotation;
	}
	if (pattern.type === "AssignmentPattern") {
		return destructuredBindingType(pattern.left, binding, annotation, environment);
	}
	if (pattern.type === "RestElement") {
		return destructuredBindingType(pattern.argument, binding, annotation, environment);
	}
	if (pattern.type === "TSParameterProperty") {
		return destructuredBindingType(pattern.parameter, binding, annotation, environment);
	}
	if (pattern.type === "ObjectPattern") {
		const members = objectMembers(annotation, environment);
		if (members === null) return null;
		for (const property of pattern.properties) {
			if (property.type !== "Property") continue;
			const name = memberName(property.key, property.computed);
			if (name === null) continue;
			const member = propertyType(members, name);
			if (member === null) continue;
			const resolved = destructuredBindingType(
				property.value as BindingPattern,
				binding,
				member,
				environment,
			);
			if (resolved !== null) return resolved;
		}
		return null;
	}
	if (pattern.type === "ArrayPattern") {
		for (const [index, element] of pattern.elements.entries()) {
			if (element === null) continue;
			if (element.type === "RestElement") {
				// The rest of an array type is that array type; a tuple's remainder is not tracked.
				const rest = unwrapTransparent(annotation);
				if (rest.type !== "TSArrayType") continue;
				const resolved = destructuredBindingType(element.argument, binding, rest, environment);
				if (resolved !== null) return resolved;
				continue;
			}
			const member = elementType(annotation, index);
			if (member === null) continue;
			const resolved = destructuredBindingType(element, binding, member, environment);
			if (resolved !== null) return resolved;
		}
	}
	return null;
}
