'use strict';

const textFields = ['yaml', 'saved', 'savedHash', 'remoteSaved', 'studioFolder', 'agent'];

function isRecord(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

/** Keep only the editor settings and YAML needed to recover an unsaved draft. */
function recoverableRulesDraft(value) {
  if (!isRecord(value)) return null;
  const draft = {};
  for (const key of textFields) {
    if (typeof value[key] === 'string') draft[key] = value[key];
  }
  if (value.version === 1) draft.version = 1;
  if (value.localImport === true && (!value.source || value.yaml !== value.saved)) draft.localImport = true;
  if (value.reviewDocument === 'partial' || value.conversion?.coverage?.completeness === 'partial') {
    draft.reviewDocument = 'partial';
  } else if (value.reviewDocument === true || value.source || value.conversion) {
    draft.reviewDocument = true;
  }
  for (const key of ['models', 'efforts']) {
    if (isRecord(value[key])) {
      draft[key] = Object.fromEntries(Object.entries(value[key]).filter(([, entry]) => typeof entry === 'string'));
    }
  }
  return draft;
}

exports.recoverableRulesDraft = recoverableRulesDraft;
