-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

import Std

set_option autoImplicit false

namespace AssistantSandbox.Execution

-- Protocol limits from rust/protocol/src/lib.rs.
def protocolVersion : Nat := 2
def maxScriptBytes : Nat := 65536
def maxOutputBytes : Nat := 1048576
def maxRunning : Nat := 8

/-- The host-side checks shared by `Sandbox::exec` and `ShellSession::run`. -/
structure Request where
  script : String
  timeoutMs : Option Nat := none
  outputLimit : Nat := 65536
  deriving Repr

def Request.accepted (request : Request) : Bool :=
  decide (request.script.utf8ByteSize ≤ maxScriptBytes) && !request.script.contains '\x00' &&
    decide (request.outputLimit ≤ maxOutputBytes) && request.timeoutMs != some 0

theorem accepted_output_limit {request : Request} (accepted : request.accepted = true) :
    request.outputLimit ≤ maxOutputBytes := by
  simp only [Request.accepted, Bool.and_eq_true, decide_eq_true_eq] at accepted
  exact accepted.1.2

@[simp] theorem zero_timeout_rejected (request : Request) :
    ({ request with timeoutMs := some 0 } : Request).accepted = false := by
  simp [Request.accepted]

/-- The projection of the host's state onto readiness and the number of pending commands. -/
inductive State where
  | starting
  | ready (pendingCommands : Nat)
  | closed
  deriving DecidableEq, Repr

/-- `releaseCommand` corresponds to removing a registered command from the host's pending map. -/
inductive Event where
  | handshake (version : Nat)
  | submitCommand
  | releaseCommand
  | disconnect
  deriving DecidableEq, Repr

def State.pendingCommands : State → Nat
  | .ready count => count
  | _ => 0

/-- Count-changing steps and lifecycle events. Output and control requests leave this projection unchanged. -/
def step : State → Event → Option State
  | .starting, .handshake version =>
    if version = protocolVersion then some (.ready 0) else none
  | .ready count, .submitCommand =>
    if count < maxRunning then some (.ready (count + 1)) else none
  | .ready (count + 1), .releaseCommand => some (.ready count)
  | .starting, .disconnect | .ready _, .disconnect => some .closed
  | _, _ => none

inductive Reachable : State → Prop where
  | initial : Reachable .starting
  | advance {before after : State} {event : Event} :
    Reachable before → step before event = some after → Reachable after

theorem step_preserves_command_limit {before after : State} {event : Event}
    (bounded : before.pendingCommands ≤ maxRunning) (transition : step before event = some after) :
    after.pendingCommands ≤ maxRunning := by
  cases before with
  | starting =>
    cases event <;> simp [step] at transition
    · obtain ⟨_, rfl⟩ := transition
      simp [State.pendingCommands]
    · subst after
      simp [State.pendingCommands]
  | ready count =>
    cases event with
    | handshake => simp [step] at transition
    | submitCommand =>
      simp [step] at transition
      obtain ⟨belowLimit, rfl⟩ := transition
      exact Nat.succ_le_of_lt belowLimit
    | releaseCommand =>
      cases count with
      | zero => simp [step] at transition
      | succ count =>
        simp [step] at transition
        subst after
        exact Nat.le_trans (Nat.le_succ count) bounded
    | disconnect =>
      simp [step] at transition
      subst after
      simp [State.pendingCommands]
  | closed => cases event <;> simp [step] at transition

theorem reachable_command_limit {state : State} (reachable : Reachable state) :
    state.pendingCommands ≤ maxRunning := by
  induction reachable with
  | initial => simp [State.pendingCommands]
  | advance _ transition bounded => exact step_preserves_command_limit bounded transition

@[simp] theorem submit_at_limit : step (.ready maxRunning) .submitCommand = none := by
  simp [step]

theorem submit_only_when_ready {before after : State}
    (submitted : step before .submitCommand = some after) :
    ∃ count, before = .ready count ∧ count < maxRunning ∧ after = .ready (count + 1) := by
  cases before with
  | starting => simp [step] at submitted
  | ready count =>
    simp only [step] at submitted
    split at submitted <;> simp_all
  | closed => simp [step] at submitted

end AssistantSandbox.Execution
