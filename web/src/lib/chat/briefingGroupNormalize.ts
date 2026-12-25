function isGenericGroupValue(val: string) {
  const lower = val.toLowerCase();

  return !val || lower === 'other' || lower === 'general';
}

function isInboxReviewItem(titleLower: string, categoryLower: string, groupKeyLower: string) {
  return (
    titleLower.startsWith('inbox item needs review') ||
    categoryLower === 'inbox_review' ||
    groupKeyLower === 'inbox_review'
  );
}

function isSlackItem(title: string, subjectLower: string, groupKeyLower: string) {
  return (
    subjectLower.startsWith('slack:') ||
    groupKeyLower.startsWith('conv:slack') ||
    /^slack\s+(mention|dm|message|reaction)\b/i.test(title)
  );
}

function extractSlackChannelFromTitle(title: string) {
  const clean = title.trim();
  const hashIdx = clean.toLowerCase().indexOf(' in #');

  if (hashIdx >= 0) {
    const rest = clean.slice(hashIdx + 5).split(/[\s(),:]+/, 1)[0] || '';
    const token = rest.replace(/^#+|[.,:]+$/g, '').trim();

    if (token) {
      return { key: `conv:slack:name:${token.toLowerCase()}`, label: `Slack · #${token}` };
    }
  }

  return null;
}

function canonicalConvGroupKey(rawKey: string) {
  const low = rawKey.trim().toLowerCase();

  if (!low.startsWith('conv:')) {
    return '';
  }

  const parts = low.split(':');

  return parts.length >= 4 ? parts.slice(0, 4).join(':') : low;
}

function canonicalSlackGroupFromSubject(subjectLower: string) {
  if (!subjectLower.startsWith('slack:')) {
    return '';
  }

  const parts = subjectLower.split(':');

  if (parts.length < 3 || !parts[2]) {
    return '';
  }

  return `conv:slack:${parts[1] || 'default'}:${parts[2]}`;
}

function normalizeSlackGroupFields(
  title: string,
  subjectLower: string,
  rawGroupKey: string,
  rawGroupLabel: string
) {
  const convCanon = canonicalConvGroupKey(rawGroupKey);
  const subjCanon = canonicalSlackGroupFromSubject(subjectLower);
  const titleChannel = extractSlackChannelFromTitle(title);

  let groupKey = rawGroupKey;

  if (convCanon) {
    groupKey = convCanon;
  } else if (subjCanon) {
    groupKey = subjCanon;
  } else if (titleChannel) {
    groupKey = titleChannel.key;
  } else if (isGenericGroupValue(rawGroupKey)) {
    groupKey = 'slack';
  }

  let groupLabel = rawGroupLabel;

  if (
    titleChannel &&
    (isGenericGroupValue(rawGroupLabel) || rawGroupLabel.toLowerCase() === 'slack')
  ) {
    groupLabel = titleChannel.label;
  } else if (isGenericGroupValue(rawGroupLabel)) {
    groupLabel = 'Slack';
  }

  return { groupKey, groupLabel };
}

function normalizeRssGroupFields(
  category: string,
  subjectLower: string,
  groupKey: string,
  groupLabel: string
) {
  const gLow = groupKey.toLowerCase();

  if (
    category.toLowerCase() !== 'rss' &&
    !/^[^.]+\.interest\./.test(gLow) &&
    !gLow.startsWith('interest:') &&
    !subjectLower.startsWith('interest:')
  ) {
    return null;
  }

  const useDefault = isGenericGroupValue(groupLabel) || groupLabel.toLowerCase() === 'rss';

  return {
    category: 'rss',
    groupKey: 'rss',
    groupLabel: useDefault ? 'Reading & RSS' : groupLabel,
  };
}

function hasCanonicalBackendGroup(category: string, groupKey: string, groupLabel: string) {
  if (isGenericGroupValue(groupKey) || isGenericGroupValue(groupLabel)) {
    return false;
  }

  const kLow = groupKey.toLowerCase();

  if (
    /^[a-z0-9_-]+\.(interest|vault|github|imessage|signal|gmessages|gsuite|doordash)\./.test(
      kLow
    ) ||
    kLow.startsWith('interest:') ||
    kLow.startsWith('conv:')
  ) {
    return false;
  }

  return groupLabel.toLowerCase() !== category.toLowerCase();
}

export function normalizeGroupFields(raw: {
  category: string;
  title: string;
  subject: string;
  groupKey: string;
  groupLabel: string;
}) {
  const titleLower = raw.title.trim().toLowerCase();
  const subjectLower = raw.subject.trim().toLowerCase();
  let category = raw.category.trim() || 'other';
  let groupKey = raw.groupKey.trim();
  let groupLabel = raw.groupLabel.trim();

  if (groupKey === 'triage-review') {
    return { category, groupKey, groupLabel: 'Needs review' };
  }

  if (isInboxReviewItem(titleLower, category.toLowerCase(), groupKey.toLowerCase())) {
    return {
      category: 'inbox_review',
      groupKey: 'inbox_review',
      groupLabel: 'Inbox Review',
    };
  }

  if (hasCanonicalBackendGroup(category, groupKey, groupLabel)) {
    return { category, groupKey, groupLabel };
  }

  if (isSlackItem(raw.title, subjectLower, groupKey.toLowerCase())) {
    category = 'slack';
    const slackFields = normalizeSlackGroupFields(raw.title, subjectLower, groupKey, groupLabel);
    groupKey = slackFields.groupKey;
    groupLabel = slackFields.groupLabel;
  }

  const rssFields = normalizeRssGroupFields(category, subjectLower, groupKey, groupLabel);

  if (rssFields) {
    return rssFields;
  }

  return { category, groupKey, groupLabel };
}
