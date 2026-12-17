## space

Read the current project and task states.

## workers

List members, worker IDs, attachment modes and capabilities.

## log

Read project events and task results. When has_more is true, pass next_after as after for the next page.

## spawn

Request a controlled Worker. Use tool=codex and an existing canonical absolute cwd within project scope. Approval permits launch. Wait for attachment before dispatch.

## dispatch

Assign an instruction to an attached worker_id. Controlled tasks start automatically. Cooperative tasks require a claim.

## steer

Send guidance to a running controlled task by task ID.

## cancel

Request cancellation by task ID. Check the outcome before reassigning work.

## finish

Close the project and retire the Router claim after all tasks settle.

## collab

Read the shared boundaries and controlled Worker guide.

## context

Read current context. For legacy inbox deliveries, repeat while next_offset is present.

## inbox

Use the reminder's item. Read all pages with action=read, then mark the same item read with action=ack.

## ask

Send a message to the Router from this Worker session.

## report

Queue a summary for the current claimed task before the turn ends. Include results, evidence and remaining gaps.

## workspace_list

List up to 100 regular file names in the approved working directory.

## log.after

The next_after cursor from the previous page, as a decimal string.

## inbox.offset

Use 0 for the first read and for ack. For subsequent reads pass next_offset as a decimal string until absent.
