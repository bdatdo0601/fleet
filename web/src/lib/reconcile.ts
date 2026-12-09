import type { JsonValue } from './decode';

type ReconcileRecord = { [key: string]: JsonValue | undefined };

function isRecord<T>(raw: T): raw is T & ReconcileRecord {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) {
    return false;
  }

  const proto: unknown = Object.getPrototypeOf(raw);

  return proto === Object.prototype || proto === null;
}

function isArray<T>(raw: T): raw is T & JsonValue[] {
  return Array.isArray(raw);
}

function deepEqualArrays(a: readonly JsonValue[], b: readonly JsonValue[]) {
  if (a.length !== b.length) {
    return false;
  }

  for (let i = 0; i < a.length; i += 1) {
    if (!deepEqualJson(a[i], b[i])) {
      return false;
    }
  }

  return true;
}

function deepEqualRecords(a: ReconcileRecord, b: ReconcileRecord) {
  const keysA = Object.keys(a);
  const keysB = Object.keys(b);

  if (keysA.length !== keysB.length) {
    return false;
  }

  for (const key of keysA) {
    if (!(key in b)) {
      return false;
    }

    if (!deepEqualJson(a[key], b[key])) {
      return false;
    }
  }

  return true;
}

function deepEqualJson(a: JsonValue | undefined, b: JsonValue | undefined) {
  if (Object.is(a, b)) {
    return true;
  }

  if (isArray(a) && isArray(b)) {
    return deepEqualArrays(a, b);
  }

  if (isRecord(a) && isRecord(b)) {
    return deepEqualRecords(a, b);
  }

  return false;
}

function patchNestedField(prevVal: JsonValue | undefined, nextVal: JsonValue | undefined) {
  if (isRecord(prevVal) && isRecord(nextVal) && Object.isExtensible(prevVal)) {
    patchRecordInPlace(prevVal, nextVal);

    return true;
  }

  if (isArray(prevVal) && isArray(nextVal) && Object.isExtensible(prevVal)) {
    patchArrayInPlace(prevVal, nextVal);

    return true;
  }

  return false;
}

function patchArrayInPlace(target: JsonValue[], next: readonly JsonValue[]) {
  if (deepEqualArrays(target, next)) {
    return;
  }

  const common = Math.min(target.length, next.length);

  for (let i = 0; i < common; i += 1) {
    const prevVal = target[i];
    const nextVal = next[i];

    if (Object.is(prevVal, nextVal)) {
      continue;
    }

    if (!patchNestedField(prevVal, nextVal)) {
      target[i] = nextVal;
    }
  }

  if (next.length > target.length) {
    target.push(...next.slice(target.length));
  } else if (next.length < target.length) {
    target.length = next.length;
  }
}

function patchRecordInPlace(target: ReconcileRecord, next: ReconcileRecord) {
  if (!Object.isExtensible(target)) {
    return;
  }

  for (const key of Object.keys(target)) {
    if (!(key in next)) {
      Reflect.deleteProperty(target, key);
    }
  }

  for (const key of Object.keys(next)) {
    const prevVal = target[key];
    const nextVal = next[key];

    if (Object.is(prevVal, nextVal)) {
      continue;
    }

    if (!patchNestedField(prevVal, nextVal)) {
      target[key] = nextVal;
    }
  }
}

function sameKeyOrder<T>(
  current: readonly T[],
  next: readonly T[],
  getKey: (item: T) => string | number
) {
  if (current.length !== next.length) {
    return false;
  }

  for (let i = 0; i < current.length; i += 1) {
    if (!Object.is(getKey(current[i]), getKey(next[i]))) {
      return false;
    }
  }

  return true;
}

function patchSameOrderArray<T>(current: T[], next: readonly T[]) {
  for (let i = 0; i < current.length; i += 1) {
    const curItem = current[i];
    const nextItem = next[i];

    if (isRecord(curItem) && isRecord(nextItem) && Object.isExtensible(curItem)) {
      patchRecordInPlace(curItem, nextItem);
    } else if (!Object.is(curItem, nextItem)) {
      current[i] = nextItem;
    }
  }

  return current;
}

function rebuildReorderedArray<T>(
  current: readonly T[],
  next: readonly T[],
  getKey: (item: T) => string | number
) {
  const prevByKey = new Map<string | number, T>();

  for (const item of current) {
    const key = getKey(item);

    if (!prevByKey.has(key)) {
      prevByKey.set(key, item);
    }
  }

  const ordered: T[] = [];

  for (const nextItem of next) {
    const key = getKey(nextItem);
    const existing = prevByKey.get(key);

    if (existing !== undefined) {
      prevByKey.delete(key);

      if (isRecord(existing) && isRecord(nextItem) && Object.isExtensible(existing)) {
        patchRecordInPlace(existing, nextItem);
        ordered.push(existing);
      } else {
        ordered.push(nextItem);
      }
    } else {
      ordered.push(nextItem);
    }
  }

  return ordered;
}

export function deepEqual<T>(a: T, b: T) {
  if (Object.is(a, b)) {
    return true;
  }

  if (isArray(a) && isArray(b)) {
    return deepEqualArrays(a, b);
  }

  if (isRecord(a) && isRecord(b)) {
    return deepEqualRecords(a, b);
  }

  return false;
}

export function reconcileValue<T>(current: T, next: T) {
  if (Object.is(current, next)) {
    return current;
  }

  if (isArray(current) && isArray(next) && Object.isExtensible(current)) {
    patchArrayInPlace(current, next);

    return current;
  }

  if (isRecord(current) && isRecord(next) && Object.isExtensible(current)) {
    patchRecordInPlace(current, next);

    return current;
  }

  return next;
}

export function reconcileKeyedArray<T>(
  current: T[],
  next: readonly T[],
  getKey: (item: T) => string | number
) {
  if (current.length === 0 && next.length === 0) {
    return current;
  }

  if (sameKeyOrder(current, next, getKey)) {
    return patchSameOrderArray(current, next);
  }

  return rebuildReorderedArray(current, next, getKey);
}
