import { messageSignature } from './api.js';
import { navigate, whileWriting } from './polling.js';
import { render } from './render.js';
import { directWorker, routeHash, validID } from './routing.js';

export function initializeDeliveryKeys(workbench) {
  workbench.viewKey = current => current.invalidWorker ? routeHash(current) + '/w/' : routeHash(current);
  workbench.scrollKey = current => JSON.stringify([workbench.serverId,
    current.tab === 'tasks' ? routeHash({ ...current, item: undefined }) : workbench.viewKey(current),
  ]);
  workbench.composerKey = (current, item) => JSON.stringify([
    workbench.serverId, current.projectId, current.workerId ? 'worker' : 'router', current.workerId ?? null, item ?? null,
  ]);
  workbench.replyDeliveryKey = (id, item) => JSON.stringify([workbench.serverId, id, 'reply', item]);
  workbench.pmoDeliveryKey = (scope, requestId) => JSON.stringify([workbench.serverId, scope, 'message', requestId]);
  workbench.messageOwnerKey = (spaceId, messageId) => JSON.stringify([spaceId, messageId]);
  workbench.terminalDeliveryStates = new Set(['answered', 'failed', 'unsupported', 'unknown']);
  workbench.isWorkerMessage = entry => entry.kind === 'message' && Boolean(entry.workerId ?? directWorker(entry.data));
  workbench.isUserMessage = entry => entry.kind === 'message' && !workbench.isWorkerMessage(entry);
  workbench.pmoDeliveriesForSpace = spaceId => [...workbench.deliveries.entries()]
    .filter(([, record]) => record.kind === 'pmo-message' && record.spaceId === spaceId);
  workbench.pmoFailureAnnouncement = state => state === 'unknown'
    ? '消息提交结果待核实，可点击消息左侧感叹号重新发送。'
    : '消息投递失败，可点击消息左侧感叹号重新发送。';
}

export function recordSpaceLogBaseline(workbench, spaceId, events) {
  let maxCursor = 0;
  const messageIds = new Set();
  for (const entry of events) {
    if (Number.isFinite(entry.cursor) && entry.cursor > maxCursor) maxCursor = entry.cursor;
    if (workbench.isUserMessage(entry) && validID(entry.data.message_id)) messageIds.add(entry.data.message_id);
  }
  workbench.spaceLogBaselines.set(spaceId, { maxCursor, messageIds });
}

function capturePmoBaseline(workbench, spaceId) {
  const seen = workbench.spaceLogBaselines.get(spaceId);
  const knownMessageIds = new Set(seen?.messageIds ?? []);
  for (const [, existing] of workbench.pmoDeliveriesForSpace(spaceId)) {
    if (validID(existing.response?.message_id)) knownMessageIds.add(existing.response.message_id);
  }
  return {
    baselineCursor: seen?.maxCursor ?? 0,
    knownMessageIds: [...knownMessageIds],
  };
}

export function matchPmoDeliveries(workbench, spaceId, events, pmoDeliveries) {
  const messages = events.filter(entry => workbench.isUserMessage(entry) && !validID(entry.data.origin_channel));
  const matches = new Map();
  const claimedEntries = new Set();

  // Pass 1: exact identity matches (message_id / delivery_id) take strict priority.
  for (const [deliveryKey, record] of pmoDeliveries) {
    const responseMsgId = record.response?.message_id;
    const responseDeliveryId = record.response?.delivery_id;
    if (!validID(responseMsgId) && !validID(responseDeliveryId)) continue;
    const matched = messages.find(entry => !claimedEntries.has(entry) && (
      (validID(responseMsgId) && entry.data.message_id === responseMsgId) ||
      (validID(responseDeliveryId) && entry.data.delivery_id === responseDeliveryId)
    ));
    if (matched) {
      matches.set(deliveryKey, matched);
      claimedEntries.add(matched);
    }
  }

  // Pass 2: reconcile `unknown` sends against realistic /log projections (no request_id)
  // using message identity, the prior log baseline, and the submitted text and quote.
  const submittingMessages = new Set(
    pmoDeliveries
      .filter(([, record]) => record.state === 'submitting')
      .map(([, record]) => messageSignature(record.body.text, record.body.reply_to_cursor)),
  );
  const unknownsByMessage = new Map();
  for (const [deliveryKey, record] of pmoDeliveries) {
    // Captions alone cannot identify a multipart submission.
    if (matches.has(deliveryKey) || record.state !== 'unknown' || record.body.images?.length) continue;
    const text = record.body?.text;
    const signature = messageSignature(text, record.body?.reply_to_cursor);
    if (typeof text !== 'string' || submittingMessages.has(signature)) continue;
    const bucket = unknownsByMessage.get(signature);
    if (bucket) bucket.push([deliveryKey, record]);
    else unknownsByMessage.set(signature, [[deliveryKey, record]]);
  }

  const isEligibleCandidate = (entry, deliveryKey, record) => {
    if (claimedEntries.has(entry)) return false;
    const msgId = entry.data.message_id;
    if (!validID(msgId)) return false;
    if (entry.data.space_id !== undefined && entry.data.space_id !== record.spaceId) return false;
    if (entry.data.text !== record.body?.text || entry.data.images?.length || entry.data.reply_to?.cursor !== record.body?.reply_to_cursor) return false;
    const sent = record.body.mentions ?? [];
    const logged = entry.data.mentions ?? [];
    if (sent.length !== logged.length || sent.some(({ worker_id, start, end }, i) =>
      worker_id !== logged[i].worker_id || start !== logged[i].start || end !== logged[i].end)) return false;
    const owner = workbench.messageOwners.get(workbench.messageOwnerKey(spaceId, msgId));
    if (owner && owner !== deliveryKey) return false;
    if (record.knownMessageIds?.includes(msgId)) return false;
    if (Number.isFinite(entry.cursor) && Number.isFinite(record.baselineCursor) &&
        entry.cursor <= record.baselineCursor) return false;
    return true;
  };

  for (const [signature, unknownRecords] of unknownsByMessage) {
    const remainingRecords = [...unknownRecords];
    const remainingCandidates = messages
      .filter(entry =>
        !claimedEntries.has(entry) &&
        validID(entry.data.message_id) &&
        (entry.data.space_id === undefined || entry.data.space_id === spaceId) &&
        messageSignature(entry.data.text, entry.data.reply_to?.cursor) === signature &&
        remainingRecords.some(([deliveryKey, record]) => isEligibleCandidate(entry, deliveryKey, record)),
      )
      .sort((a, b) => (Number.isFinite(a.cursor) ? a.cursor : Infinity) - (Number.isFinite(b.cursor) ? b.cursor : Infinity));
    if (!remainingCandidates.length) continue;

    let progress = true;
    while (progress) {
      progress = false;
      for (let i = 0; i < remainingCandidates.length; i++) {
        const entry = remainingCandidates[i];
        const eligible = remainingRecords.filter(([deliveryKey, record]) => isEligibleCandidate(entry, deliveryKey, record));
        if (eligible.length !== 1) continue;
        const [deliveryKey] = eligible[0];
        matches.set(deliveryKey, entry);
        claimedEntries.add(entry);
        remainingCandidates.splice(i, 1);
        remainingRecords.splice(remainingRecords.indexOf(eligible[0]), 1);
        progress = true;
        break;
      }
    }

    const activeRecords = remainingRecords
      .filter(([deliveryKey, record]) => remainingCandidates.some(entry => isEligibleCandidate(entry, deliveryKey, record)))
      .sort(([, a], [, b]) => (a.baselineCursor ?? 0) - (b.baselineCursor ?? 0));
    if (!activeRecords.length || remainingCandidates.length < activeRecords.length) continue;

    const tentative = [];
    const used = new Set();
    for (const [deliveryKey, record] of activeRecords) {
      const entry = remainingCandidates.find(candidate => !used.has(candidate) && isEligibleCandidate(candidate, deliveryKey, record));
      if (!entry) break;
      used.add(entry);
      tentative.push([deliveryKey, entry]);
    }
    if (tentative.length === activeRecords.length) {
      for (const [deliveryKey, entry] of tentative) {
        matches.set(deliveryKey, entry);
        claimedEntries.add(entry);
      }
    }
  }

  return matches;
}

export function prunePmoDeliveries(workbench, spaceId, events) {
  const repliedIds = new Set(events.filter(e => e.kind === 'reply').map(e => e.data.item_id).filter(validID));
  const receiptStates = new Map(events
    .filter(e => e.kind === 'delivery_receipt' && validID(e.data.delivery_id))
    .map(e => [e.data.delivery_id, e.data.delivery_state]));
  const pmoDeliveries = workbench.pmoDeliveriesForSpace(spaceId);
  const matches = matchPmoDeliveries(workbench, spaceId, events, pmoDeliveries);
  let reconciledUnknown = false;
  for (const [key, record] of pmoDeliveries) {
    if (record.state === 'submitting') continue;
    const matched = matches.get(key);
    if (!matched) continue;
    if (validID(matched.data.message_id)) {
      workbench.messageOwners.set(workbench.messageOwnerKey(spaceId, matched.data.message_id), key);
    }
    const effectiveState = validID(matched.data.message_id) && repliedIds.has(matched.data.message_id)
      ? 'answered'
      : ((validID(matched.data.delivery_id) ? receiptStates.get(matched.data.delivery_id) : undefined) ?? matched.data.delivery_state);
    if (record.state !== 'ready' || effectiveState === 'delivered' || workbench.terminalDeliveryStates.has(effectiveState)) {
      if (record.state === 'unknown') reconciledUnknown = true;
      workbench.deliveries.delete(key);
    }
  }
  return { reconciledUnknown };
}

export async function submitPmoMessage(workbench, { scope, spaceId, deliveryKey, body, selection, quote }) {
  const recordKey = deliveryKey ?? workbench.pmoDeliveryKey(scope, body.request_id);
  const prior = workbench.deliveries.get(recordKey);
  if (prior?.state === 'submitting') return;
  const payload = prior?.body ?? body;
  if (!payload) return;
  const baseline = prior?.state === 'unknown'
    ? { baselineCursor: prior.baselineCursor ?? 0, knownMessageIds: prior.knownMessageIds ?? [] }
    : capturePmoBaseline(workbench, spaceId);
  const record = {
    kind: 'pmo-message',
    scope,
    spaceId,
    state: 'submitting',
    body: payload,
    selection: prior?.selection ?? selection,
    quote: prior?.quote ?? quote,
    ...baseline,
  };
  workbench.deliveries.set(recordKey, record);
  if (workbench.route?.state === 'ready' && scope === workbench.viewKey(workbench.route)) render(workbench);
  const result = await whileWriting(workbench, () => workbench.api.message(spaceId, payload));
  if (workbench.deliveries.get(recordKey) !== record) return;
  if (result.state === 'ready') {
    if (validID(result.value?.message_id)) {
      workbench.messageOwners.set(workbench.messageOwnerKey(spaceId, result.value.message_id), recordKey);
    }
    for (const { url } of record.selection ?? []) URL.revokeObjectURL(url);
    workbench.deliveries.set(recordKey, { ...record, selection: undefined, state: 'ready', response: result.value });
    if (workbench.route?.state === 'ready' && scope === workbench.viewKey(workbench.route)) {
      workbench.announce('消息已保存。');
      render(workbench);
      void navigate(workbench);
    }
  } else {
    const message = result.code === 'too_large' ? '图片或消息超出发送大小限制。'
      : result.code === 'invalid' && payload.images?.length ? '无法发送图片。请确认图片格式后重试。' : undefined;
    workbench.deliveries.set(recordKey, { ...record, state: result.state, message });
    const activeView = workbench.route?.state === 'ready' && scope === workbench.viewKey(workbench.route);
    if (result.state === 'unknown' && activeView && workbench.view?.log?.state === 'ready') {
      const { reconciledUnknown } = prunePmoDeliveries(workbench, spaceId, workbench.view.log.value);
      if (reconciledUnknown && !workbench.deliveries.has(recordKey)) {
        if (!workbench.pmoDeliveriesForSpace(spaceId).some(([, item]) => item.state === 'unknown')) {
          workbench.announce('消息已保存。');
        }
        render(workbench);
        return;
      }
    }
    if (activeView) {
      workbench.announce(message ?? workbench.pmoFailureAnnouncement(result.state));
      render(workbench);
    }
  }
}
