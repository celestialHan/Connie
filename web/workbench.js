import { configureAPI } from './workbench/api.js';
import { mountAppearance, mountRail } from './workbench/appearance.js';
import { initializeConversationCards } from './workbench/conversation-cards.js';
import { initializeDeliveryKeys } from './workbench/deliveries.js';
import { listenToDialog } from './workbench/dialogs.js';
import { enterWorkbench } from './workbench/login.js';
import { mountDOM } from './workbench/dom.js';
import { configureDomain, spaceFields, taskFields, workerFields } from './workbench/domain.js';
import { initializePolling, listenToLifecycle, listenToNavigationControls } from './workbench/polling.js';
import { directWorker, esc, validID } from './workbench/routing.js';
import { initializeSessionPicker } from './workbench/session-picker.js';
import { initializeProjectReaders, initializeSession } from './workbench/session-state.js';

export { routeHash, routeState, parseRoute, returnRoute } from './workbench/routing.js';
export {
  memberStatus, memberAgent, memberUser, memberGroups, pinBottomThreshold, isPinnedToBottom, completionNote,
  associateConversationEvents, memberName, mentionQuery, mentionCandidates, applyMention, mentionSegments, parseLinkSegments, safeHttpHref,
} from './workbench/domain.js';
export { requestGate, readState, listState, createAPI, loadView } from './workbench/api.js';
export { createSpaceErrorMessage } from './workbench/constants.js';

configureDomain({ validID, directWorker });
configureAPI({ esc, validID, spaceFields, taskFields, workerFields });
export * from './workbench/preferences.js';
export { readEditorText, domPositionToTextOffset, textOffsetToDomPosition } from './workbench/editor-dom.js';
export { approvalMachine, approvalPhase } from './workbench/approval.js';

export function startWorkbench({
  signedIn = false,
  now = Date.now,
  setTimer = globalThis.setTimeout.bind(globalThis),
  clearTimer = globalThis.clearTimeout.bind(globalThis),
  fetcher = globalThis.fetch.bind(globalThis),
} = {}) {
  const workbench = { signedIn, now, setTimer, clearTimer, fetcher };
  mountDOM(workbench);
  mountAppearance(workbench);
  mountRail(workbench);
  initializeSession(workbench);
  initializeDeliveryKeys(workbench);
  initializeProjectReaders(workbench);
  initializeSessionPicker(workbench);
  listenToDialog(workbench);
  listenToNavigationControls(workbench);
  initializePolling(workbench);
  initializeConversationCards(workbench);
  listenToLifecycle(workbench);
}

if (typeof document !== 'undefined') void enterWorkbench(startWorkbench);
