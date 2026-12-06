-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

import Std

set_option autoImplicit false

namespace AssistantSandbox.Launch

def workspace : String := "/root/workspace"

/-- The inputs to the pure checks in Rust's `prepare`, before host I/O. -/
structure Config where
  memoryMiB : Option Nat := none
  sharedWorkspace : Bool := false
  readOnly : Bool := false
  mountTargets : List String := []
  script : String := ""
  term : String := ""
  deriving Repr

def Config.effectiveMemory (config : Config) : Nat := config.memoryMiB.getD 4096

def normalizeTarget (target : String) : String :=
  if target == "/work" then workspace else target

def Config.normalizedTargets (config : Config) : List String :=
  config.mountTargets.map normalizeTarget

def reservedTargets : List String := ["/dev", "/proc", "/run", "/sys"]

def withinTarget (root target : String) : Bool :=
  target == root || (root ++ "/").isPrefixOf target

/-- Check a guest target after applying the `/work` alias. -/
def targetAllowed (sharedWorkspace : Bool) (target : String) : Bool :=
  "/".isPrefixOf target && !target.endsWith "/" && !target.contains '\x00' &&
    ((target.splitOn "/").drop 1).all (fun part => part != "" && part != "." && part != "..") &&
    target != "/root" && !(sharedWorkspace && target == workspace) &&
    !reservedTargets.any (fun root => withinTarget root target)

/-- Acceptance by the pure launch checks. Filesystem checks can still fail at runtime. -/
def Config.accepted (config : Config) : Bool :=
  decide (256 ≤ config.effectiveMemory ∧ config.effectiveMemory ≤ 16384) &&
    decide (config.mountTargets.length ≤ 14) &&
    decide (config.script.utf8ByteSize ≤ 65536) && !config.script.contains '\x00' &&
    decide (config.term.utf8ByteSize ≤ 256) && !config.term.contains '\x00' &&
    (!config.readOnly || config.sharedWorkspace) &&
    config.normalizedTargets.all (targetAllowed config.sharedWorkspace) &&
    decide config.normalizedTargets.Nodup

theorem memory_in_range {config : Config} (accepted : config.accepted = true) :
    256 ≤ config.effectiveMemory ∧ config.effectiveMemory ≤ 16384 := by
  simp only [Config.accepted, Bool.and_eq_true, decide_eq_true_eq] at accepted
  grind

theorem read_only_requires_workspace {config : Config} (accepted : config.accepted = true)
    (readOnly : config.readOnly = true) : config.sharedWorkspace = true := by
  simp only [Config.accepted, Bool.and_eq_true, readOnly, Bool.not_true, Bool.false_or] at accepted
  grind

theorem normalized_targets_unique {config : Config} (accepted : config.accepted = true) :
    config.normalizedTargets.Nodup := by
  simp only [Config.accepted, Bool.and_eq_true, decide_eq_true_eq] at accepted
  exact accepted.2

theorem normalized_target_allowed {config : Config} (accepted : config.accepted = true)
    {target : String} (member : target ∈ config.normalizedTargets) :
    targetAllowed config.sharedWorkspace target = true := by
  simp only [Config.accepted, Bool.and_eq_true, List.all_eq_true] at accepted
  exact accepted.1.2 target member

theorem shared_workspace_excluded {config : Config} (accepted : config.accepted = true)
    (shared : config.sharedWorkspace = true) : workspace ∉ config.normalizedTargets := by
  intro member
  have allowed := normalized_target_allowed accepted member
  simp [targetAllowed, shared] at allowed

theorem reserved_target_excluded {config : Config} (accepted : config.accepted = true)
    {root target : String} (reserved : root ∈ reservedTargets)
    (within : withinTarget root target = true) : target ∉ config.normalizedTargets := by
  intro member
  have allowed := normalized_target_allowed accepted member
  have isReserved : reservedTargets.any (fun root => withinTarget root target) = true :=
    List.any_eq_true.mpr ⟨root, reserved, within⟩
  simp [targetAllowed, isReserved] at allowed

end AssistantSandbox.Launch
