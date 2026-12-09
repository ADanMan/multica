# Chat history reveal evidence

Attachment carrier for [upstream PR #12396](https://github.com/multica-ai/multica/pull/12396).

The recordings use two synthetic completed chats in the running web app and a controlled 650 ms delay on the target history request. No model or production data is used. The original source has zero interpolated fade frames; the fix has fifteen. Reduced motion has zero interpolated frames in both cases, and the floating window remains the same size.

The source change belongs to the upstream PR. This branch only retains review evidence and must not be merged into the application.
