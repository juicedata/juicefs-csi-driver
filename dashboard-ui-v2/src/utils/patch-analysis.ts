/*
 * Copyright 2026 Juicedata Inc
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import { LabelSelector, LabelSelectorRequirement } from 'kubernetes-types/meta/v1'

import { mountPodPatch, pvcSelector } from '@/types/config.ts'

export type SelectorMode = 'all' | 'sc' | 'pvc' | 'labels' | 'combined'

export function formatMatchExpressions(
  exprs?: LabelSelectorRequirement[],
): string {
  if (!exprs || exprs.length === 0) return ''
  return exprs
    .map((e) => {
      if (e.values && e.values.length > 0) {
        return `${e.key} ${e.operator} (${e.values.join(', ')})`
      }
      return `${e.key} ${e.operator}`
    })
    .join(', ')
}

export function getPatchNodeSelector(
  patch?: mountPodPatch,
): LabelSelector | undefined {
  const origin = patch?._origin as { nodeSelector?: LabelSelector } | undefined
  const ns = origin?.nodeSelector
  if (!ns) return undefined
  const hasLabels = ns.matchLabels && Object.keys(ns.matchLabels).length > 0
  const hasExprs = ns.matchExpressions && ns.matchExpressions.length > 0
  return hasLabels || hasExprs ? ns : undefined
}

export function getPVCSelectorMode(selector?: pvcSelector): SelectorMode {
  if (!selector) return 'all'
  const hasName = Boolean(selector.matchName?.trim())
  const hasSC = Boolean(selector.matchStorageClassName?.trim())
  const hasLabels = Boolean(
    selector.matchLabels?.some((kv) => kv?.key || kv?.value),
  )
  const hasExprs = Boolean(selector.matchExpressions?.length)

  if (hasExprs) return 'combined'
  const count = [hasName, hasSC, hasLabels].filter(Boolean).length
  if (count === 0) return 'all'
  if (count > 1) return 'combined'
  if (hasSC) return 'sc'
  if (hasName) return 'pvc'
  return 'labels'
}

export function isPVCSelectorAll(patch?: mountPodPatch): boolean {
  return getPVCSelectorMode(patch?.pvcSelector) === 'all'
}

function getReplaceFields(patch?: mountPodPatch): string[] {
  if (!patch) return []
  const fields: string[] = []
  if (patch.ceMountImage) fields.push('ceMountImage')
  if (patch.eeMountImage) fields.push('eeMountImage')
  if (patch.imagePullPolicy) fields.push('imagePullPolicy')
  if (patch.dnsPolicy) fields.push('dnsPolicy')
  if (patch.hostNetwork === 'on' || patch.hostNetwork === 'off') {
    fields.push('hostNetwork')
  }
  if (patch.hostPID === 'on' || patch.hostPID === 'off') {
    fields.push('hostPID')
  }
  if (
    patch.terminationGracePeriodSeconds !== undefined &&
    patch.terminationGracePeriodSeconds !== null
  ) {
    fields.push('terminationGracePeriodSeconds')
  }
  if (
    patch.resources?.requests?.cpu ||
    patch.resources?.requests?.memory ||
    patch.resources?.limits?.cpu ||
    patch.resources?.limits?.memory ||
    patch._origin?.resources !== undefined
  ) {
    fields.push('resources')
  }
  if (
    patch.mountOptions?.some((o) => o?.value) ||
    (Array.isArray(patch._origin?.mountOptions) &&
      patch._origin.mountOptions.length === 0)
  ) {
    fields.push('mountOptions')
  }
  if (
    patch.env?.some((e) => e?.name) ||
    (Array.isArray(patch._origin?.env) && patch._origin.env.length === 0)
  ) {
    fields.push('env')
  }
  if (
    patch.cacheDirs?.length ||
    (Array.isArray(patch._origin?.cacheDirs) &&
      patch._origin.cacheDirs.length === 0)
  ) {
    fields.push('cacheDirs')
  }
  return fields
}

function scopeKey(patch?: mountPodPatch): string | null {
  if (!patch || getPatchNodeSelector(patch)) return null
  const mode = getPVCSelectorMode(patch.pvcSelector)
  if (mode === 'all') return 'all'
  if (mode === 'sc') return `sc:${patch.pvcSelector?.matchStorageClassName?.trim()}`
  if (mode === 'pvc') return `pvc:${patch.pvcSelector?.matchName?.trim()}`
  return null
}

export type PatchWarning = {
  kind: 'catchAllOverrides' | 'catchAllOrder' | 'sameScopeOverrides' | 'scIgnoresLabels'
  patchIndex: number
  targetIndex?: number
  fields?: string[]
}

export function analyzePatchConflicts(patches?: mountPodPatch[]): PatchWarning[] {
  if (!patches || patches.length === 0) return []
  const warnings: PatchWarning[] = []

  // 1. Single-patch selector caveat: matchStorageClassName short-circuits matchLabels
  patches.forEach((patch, idx) => {
    const sel = patch?.pvcSelector
    const hasSC = Boolean(sel?.matchStorageClassName?.trim())
    const hasLabels = Boolean(
      sel?.matchLabels?.some((kv) => kv?.key || kv?.value) ||
        sel?.matchExpressions?.length,
    )
    if (hasSC && hasLabels) {
      warnings.push({
        kind: 'scIgnoresLabels',
        patchIndex: idx,
      })
    }
  })

  // 2. Pairwise ordering & override checks
  const fieldsByPatch = patches.map((p) => getReplaceFields(p))
  for (let j = 1; j < patches.length; j++) {
    const later = patches[j]
    if (!later) continue
    const laterNodeSel = getPatchNodeSelector(later)
    const laterAll = isPVCSelectorAll(later) && !laterNodeSel
    const laterFields = new Set(fieldsByPatch[j])
    const laterScope = scopeKey(later)

    let catchAllWarned = false
    for (let i = 0; i < j; i++) {
      const earlier = patches[i]
      if (!earlier) continue
      const earlierAll = isPVCSelectorAll(earlier) && !getPatchNodeSelector(earlier)
      const overlap = fieldsByPatch[i].filter((f) => laterFields.has(f))

      if (laterAll && !earlierAll) {
        if (overlap.length > 0) {
          warnings.push({
            kind: 'catchAllOverrides',
            patchIndex: j,
            targetIndex: i,
            fields: overlap,
          })
          catchAllWarned = true
        }
      } else if (laterScope && scopeKey(earlier) === laterScope && overlap.length > 0) {
        warnings.push({
          kind: 'sameScopeOverrides',
          patchIndex: j,
          targetIndex: i,
          fields: overlap,
        })
      }
    }

    if (laterAll && !catchAllWarned) {
      const hasSpecificBefore = patches
        .slice(0, j)
        .some((p) => p && !isPVCSelectorAll(p))
      if (hasSpecificBefore) {
        warnings.push({
          kind: 'catchAllOrder',
          patchIndex: j,
        })
      }
    }
  }

  return warnings
}
