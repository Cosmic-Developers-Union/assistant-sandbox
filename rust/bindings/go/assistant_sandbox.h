// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

#ifndef ASSISTANT_SANDBOX_H
#define ASSISTANT_SANDBOX_H

#include <stddef.h>
#include <stdint.h>

typedef struct AsbConsole AsbConsole;
typedef struct AsbSandbox AsbSandbox;
typedef struct AsbDiagnostics AsbDiagnostics;
typedef struct AsbShell AsbShell;
typedef struct AsbExecution AsbExecution;
typedef struct AsbDesktop AsbDesktop;
typedef struct AsbVnc AsbVnc;

typedef struct {
    uint8_t *data;
    size_t len;
} AsbBytes;

typedef struct {
    int status;
    AsbBytes message;
} AsbError;

enum { ASB_OK, ASB_ERROR, ASB_TIMEOUT, ASB_EOF };
enum { ASB_OUTPUT = 1, ASB_FINISHED };
enum { ASB_EXITED = 1, ASB_CANCELLED, ASB_TIMED_OUT, ASB_FAILED };

typedef struct {
    int kind, stream, outcome, code;
    uint8_t stdout_truncated, stderr_truncated, shell_closed;
    AsbBytes data;
} AsbEvent;

// Returned handles and byte slices belong to the caller. Free them with the matching
// destructor after the last use. Calls may share a live handle across threads.
void asb_free_bytes(AsbBytes);
AsbError asb_console_start(const char *, const char *, AsbConsole **);
AsbError asb_prepare_qemu(const char *, const char *);
AsbError asb_console_read(const AsbConsole *, uint8_t, uint8_t *, size_t, size_t *);
AsbError asb_console_write(const AsbConsole *, const uint8_t *, size_t);
AsbError asb_console_wait(const AsbConsole *, int *);
void asb_console_eof(const AsbConsole *);
void asb_console_stop(const AsbConsole *);
void asb_free_console(AsbConsole *);

AsbError asb_sandbox_start(const char *, const char *, AsbSandbox **);
AsbError asb_sandbox_ready(const AsbSandbox *, uint64_t);
AsbError asb_sandbox_diagnostics(const AsbSandbox *, AsbDiagnostics **);
AsbError asb_diagnostics_read(AsbDiagnostics *, uint8_t *, size_t, size_t *);
void asb_free_diagnostics(AsbDiagnostics *);
AsbError asb_sandbox_exec(const AsbSandbox *, const char *, uint64_t, size_t, AsbExecution **);
AsbError asb_sandbox_cancel(const AsbSandbox *, uint64_t);
AsbError asb_sandbox_open_shell(const AsbSandbox *, uint64_t, AsbShell **);
AsbError asb_sandbox_desktop(const AsbSandbox *, uint64_t, AsbDesktop **);
AsbError asb_sandbox_destroy(const AsbSandbox *);
void asb_sandbox_stop(const AsbSandbox *);
void asb_free_sandbox(AsbSandbox *);

uint64_t asb_shell_id(const AsbShell *);
AsbError asb_shell_run(const AsbShell *, const char *, uint64_t, size_t, AsbExecution **);
AsbError asb_shell_interrupt(const AsbShell *, uint64_t);
AsbError asb_shell_close(const AsbShell *, uint64_t);
void asb_free_shell(AsbShell *);

uint64_t asb_execution_id(const AsbExecution *);
AsbError asb_execution_next(const AsbExecution *, uint64_t, AsbEvent *);
void asb_free_execution(AsbExecution *);

AsbError asb_desktop_frame(const AsbDesktop *, const char *, uint64_t, AsbBytes *);
AsbError asb_desktop_open_vnc(const AsbDesktop *, AsbVnc **);
void asb_desktop_close(const AsbDesktop *);
void asb_free_desktop(AsbDesktop *);

AsbError asb_vnc_read(const AsbVnc *, uint64_t, AsbBytes *);
AsbError asb_vnc_write(const AsbVnc *, const uint8_t *, size_t);
AsbError asb_vnc_close(const AsbVnc *);
void asb_free_vnc(AsbVnc *);

#endif
