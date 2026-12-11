/*
 * Copyright 2024 Juicedata Inc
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
import { Quantity } from 'kubernetes-types/api/resource'
import {
  EnvVar,
  Lifecycle,
  Probe,
  ResourceRequirements,
  Volume,
  VolumeDevice,
  VolumeMount,
} from 'kubernetes-types/core/v1'
import { LabelSelectorRequirement } from 'kubernetes-types/meta/v1'

import {
  MountPatchCacheDir,
  OriginConfig,
  OriginMountPodPatch,
  OriginPVCSelector,
} from '@/types/k8s.ts'

// TriState models an optional (*bool) switch in the global config: 'default'
// means the key is omitted and the CSI driver falls back to its built-in default.
export type TriState = 'default' | 'on' | 'off'

export type GlobalSwitchKey =
  | 'enableNodeSelector'
  | 'enableKubeletListMountPod'
  | 'enableNativeSidecar'
  | 'enableSetQuota'
  | 'enableControllerSetQuota'
  | 'enableAutoRemoveRequestResources'
  | 'enableAutoAbortStuckMountPod'
  | 'enableLazyUmountTarget'

export type GlobalSwitch = {
  key: GlobalSwitchKey
  // true for *bool fields in pkg/config.Config, which support "unset"
  optional: boolean
  // locale id describing what "default" resolves to; only for optional switches
  defaultDesc?: string
}

// Keep in sync with pkg/config.Config.
export const globalSwitches: GlobalSwitch[] = [
  { key: 'enableNodeSelector', optional: false },
  { key: 'enableKubeletListMountPod', optional: false },
  {
    key: 'enableNativeSidecar',
    optional: true,
    defaultDesc: 'defaultNativeSidecar',
  },
  { key: 'enableSetQuota', optional: true, defaultDesc: 'defaultOn' },
  { key: 'enableControllerSetQuota', optional: true, defaultDesc: 'defaultOn' },
  {
    key: 'enableAutoRemoveRequestResources',
    optional: true,
    defaultDesc: 'defaultOn',
  },
  {
    key: 'enableAutoAbortStuckMountPod',
    optional: true,
    defaultDesc: 'defaultOn',
  },
  { key: 'enableLazyUmountTarget', optional: true, defaultDesc: 'defaultOn' },
]

export type Config = {
  enableNodeSelector?: boolean
  enableKubeletListMountPod?: boolean
  enableNativeSidecar?: TriState
  enableSetQuota?: TriState
  enableControllerSetQuota?: TriState
  enableAutoRemoveRequestResources?: TriState
  enableAutoAbortStuckMountPod?: TriState
  enableLazyUmountTarget?: TriState
  mountPodPatches?: mountPodPatch[]
  // the parsed config this form state was built from, used to keep fields
  // (and key order) that the form does not manage when converting back
  _origin?: OriginConfig
}

export type mountPodPatch = {
  pvcSelector?: pvcSelector
  _origin?: OriginMountPodPatch
} & MountPatch

export type pvcSelector = {
  matchStorageClassName?: string
  matchName?: string
  matchLabels?: KeyValue[]
  matchExpressions?: Array<LabelSelectorRequirement>
}

export type KeyValueRequirement = {
  key: string
  operator: string
  values?: KeyValue[]
}

export const DELETE_DELAY_ANNOTATION = 'juicefs-delete-delay'
export const CLEAN_CACHE_ANNOTATION = 'juicefs-clean-cache'

export const isManagedAnnotationKey = (key?: string): boolean =>
  key === DELETE_DELAY_ANNOTATION || key === CLEAN_CACHE_ANNOTATION

export type MountPatch = {
  ceMountImage?: string
  eeMountImage?: string
  cacheDirs?: MountPatchCacheDir[]
  labels?: KeyValue[]
  annotations?: KeyValue[]
  hostNetwork?: TriState
  hostPID?: TriState
  deleteDelay?: string
  cleanCache?: TriState
  imagePullPolicy?: string
  dnsPolicy?: string
  livenessProbe?: Probe
  readinessProbe?: Probe
  startupProbe?: Probe
  lifecycle?: Lifecycle
  resources?: resource
  clearResources?: boolean
  terminationGracePeriodSeconds?: number
  volumes?: Volume[]
  volumeDevices?: VolumeDevice[]
  volumeMounts?: VolumeMount[]
  env?: (EnvVar & { valueType?: EnvValueType })[]
  mountOptions?: KeyValue[]
}

export type EnvValueType =
  | 'value'
  | 'configMapKeyRef'
  | 'secretKeyRef'
  | 'fieldRef'
  | 'unsupported'

export type resource = {
  limits?: {
    cpu?: string
    memory?: string
  }
  requests?: {
    cpu?: string
    memory?: string
  }
}

export type KeyValue = {
  key: string
  value: string
}

// Top-level keys of config.yaml edited by the form.
const managedConfigKeys = [
  ...globalSwitches.map((s) => s.key),
  'mountPodPatch',
] as const

// Keys of a mountPodPatch entry edited by the form. Everything else (volumes,
// probes, nodeSelector, dnsConfig, initContainers, ...) is carried over as is.
const managedPatchKeys = [
  'pvcSelector',
  'ceMountImage',
  'eeMountImage',
  'imagePullPolicy',
  'labels',
  'annotations',
  'mountOptions',
  'env',
  'resources',
  'hostNetwork',
  'hostPID',
  'dnsPolicy',
  'terminationGracePeriodSeconds',
  'cacheDirs',
] as const

const managedPVCSelectorKeys = [
  'matchName',
  'matchStorageClassName',
  'matchLabels',
  'matchExpressions',
] as const

// mergeWithOrigin returns `origin` with the `managed` keys replaced by the
// values from `values`. Unmanaged keys and the original key order are kept so
// that editing in the form never drops config it cannot render. Keys whose
// value is undefined are removed.
export const mergeWithOrigin = <T extends object>(
  origin: object | undefined,
  managed: readonly string[],
  values: object,
): T => {
  const src = (origin ?? {}) as Record<string, unknown>
  const vals = values as Record<string, unknown>
  const out: Record<string, unknown> = {}
  for (const k of Object.keys(src)) {
    out[k] = managed.includes(k) ? vals[k] : src[k]
  }
  for (const k of managed) {
    if (!(k in out)) out[k] = vals[k]
  }
  for (const k of Object.keys(out)) {
    if (out[k] === undefined) delete out[k]
  }
  return out as T
}

export const toTriState = (v?: boolean): TriState =>
  v === undefined || v === null ? 'default' : v ? 'on' : 'off'

export const fromTriState = (v?: TriState): boolean | undefined =>
  v === 'on' ? true : v === 'off' ? false : undefined

export const ToConfig = (originConfig: OriginConfig): Config => {
  const convertMap = (input?: {
    [name: string]: string
  }): KeyValue[] | undefined => {
    if (!input || typeof input !== 'object') {
      return []
    }

    const output: KeyValue[] = []
    for (const key in input) {
      const value = input[key]
      output.push({
        key: key,
        value: value,
      })
    }

    return output
  }

  const convertOptions = (input?: string[]): KeyValue[] | undefined => {
    if (!Array.isArray(input)) {
      return []
    }

    const output: KeyValue[] = []
    input.forEach((option) => {
      if (option) {
        output.push({
          key: option,
          value: option,
        })
      }
    })

    return output
  }

  const convertEnvs = (
    input?: EnvVar[],
  ): (EnvVar & { valueType?: EnvValueType })[] | undefined => {
    if (!Array.isArray(input)) {
      return []
    }

    const output: (EnvVar & { valueType?: EnvValueType })[] = []
    input.forEach((env) => {
      if (env && env.name) {
        let valueType: EnvValueType = 'value'
        if (env.valueFrom?.configMapKeyRef) {
          valueType = 'configMapKeyRef'
        } else if (env.valueFrom?.secretKeyRef) {
          valueType = 'secretKeyRef'
        } else if (env.valueFrom?.fieldRef) {
          valueType = 'fieldRef'
        } else if (env.valueFrom) {
          valueType = 'unsupported'
        }
        const clonedValueFrom = env.valueFrom
          ? {
              ...env.valueFrom,
              ...(env.valueFrom.configMapKeyRef
                ? { configMapKeyRef: { ...env.valueFrom.configMapKeyRef } }
                : {}),
              ...(env.valueFrom.secretKeyRef
                ? { secretKeyRef: { ...env.valueFrom.secretKeyRef } }
                : {}),
              ...(env.valueFrom.fieldRef
                ? { fieldRef: { ...env.valueFrom.fieldRef } }
                : {}),
            }
          : undefined
        output.push({
          ...env,
          ...(clonedValueFrom ? { valueFrom: clonedValueFrom } : {}),
          valueType,
        })
      }
    })

    return output
  }

  const convertPVCSelector = (
    input?: OriginPVCSelector,
  ): pvcSelector | undefined => {
    if (!input || typeof input !== 'object') {
      return {}
    }

    const output: pvcSelector = {}
    if (input.matchLabels && typeof input.matchLabels === 'object') {
      output.matchLabels = convertMap(input.matchLabels)
    }
    if (Array.isArray(input.matchExpressions)) {
      output.matchExpressions = input.matchExpressions.map((expr) => ({
        ...expr,
        ...(expr.values ? { values: [...expr.values] } : {}),
      }))
    }
    if (input.matchName) {
      output.matchName = input.matchName
    }
    if (input.matchStorageClassName) {
      output.matchStorageClassName = input.matchStorageClassName
    }
    return output
  }

  const convertCacheDir = (
    input?: MountPatchCacheDir[] | undefined,
  ): MountPatchCacheDir[] | undefined => {
    if (!Array.isArray(input)) {
      return []
    }
    return input.map((item) => ({ ...item }))
  }

  if (!originConfig) {
    return {}
  }
  if (typeof originConfig !== 'object' || Array.isArray(originConfig)) {
    throw new Error('Invalid config YAML: root must be a mapping')
  }
  if (
    originConfig.mountPodPatch !== undefined &&
    originConfig.mountPodPatch !== null &&
    !Array.isArray(originConfig.mountPodPatch)
  ) {
    throw new Error('Invalid config YAML: mountPodPatch must be a list')
  }

  const splitAnnotations = (input?: { [name: string]: string }) => {
    let deleteDelay: string | undefined
    let cleanCache: TriState = 'default'
    const rest: KeyValue[] = []
    if (input && typeof input === 'object') {
      for (const key in input) {
        const value = input[key]
        if (key === DELETE_DELAY_ANNOTATION && value) {
          deleteDelay = value
          continue
        }
        if (
          key === CLEAN_CACHE_ANNOTATION &&
          (value === 'true' || value === 'false')
        ) {
          cleanCache = value === 'true' ? 'on' : 'off'
          continue
        }
        rest.push({ key, value })
      }
    }
    return { deleteDelay, cleanCache, annotations: rest }
  }

  return {
    _origin: originConfig,
    enableNodeSelector: originConfig.enableNodeSelector,
    enableKubeletListMountPod: originConfig.enableKubeletListMountPod,
    enableNativeSidecar: toTriState(originConfig.enableNativeSidecar),
    enableSetQuota: toTriState(originConfig.enableSetQuota),
    enableControllerSetQuota: toTriState(originConfig.enableControllerSetQuota),
    enableAutoRemoveRequestResources: toTriState(
      originConfig.enableAutoRemoveRequestResources,
    ),
    enableAutoAbortStuckMountPod: toTriState(
      originConfig.enableAutoAbortStuckMountPod,
    ),
    enableLazyUmountTarget: toTriState(originConfig.enableLazyUmountTarget),
    mountPodPatches: originConfig.mountPodPatch
      ? originConfig.mountPodPatch.map((rawPatch) => {
          const patch =
            rawPatch && typeof rawPatch === 'object' ? rawPatch : {}
          const { deleteDelay, cleanCache, annotations } = splitAnnotations(
            patch.annotations,
          )
          const hasResourcesObject =
            patch.resources !== undefined &&
            patch.resources !== null &&
            typeof patch.resources === 'object'
          return {
            ...patch,
            _origin: patch,
            pvcSelector: convertPVCSelector(patch.pvcSelector),
            hostNetwork: toTriState(patch.hostNetwork),
            hostPID: toTriState(patch.hostPID),
            deleteDelay,
            cleanCache,
            labels: convertMap(patch.labels),
            annotations,
            mountOptions: convertOptions(patch.mountOptions),
            env: convertEnvs(patch.env),
            resources:
              hasResourcesObject && Object.keys(patch.resources!).length > 0
                ? {
                    requests: patch.resources!.requests
                      ? {
                          cpu: patch.resources!.requests['cpu'],
                          memory: patch.resources!.requests['memory'],
                        }
                      : undefined,
                    limits: patch.resources!.limits
                      ? {
                          cpu: patch.resources!.limits['cpu'],
                          memory: patch.resources!.limits['memory'],
                        }
                      : undefined,
                  }
                : undefined,
            clearResources:
              hasResourcesObject && Object.keys(patch.resources!).length === 0,
            cacheDirs: convertCacheDir(patch.cacheDirs),
          }
        })
      : undefined,
  }
}

export const ToOriginConfig = (config: Config): OriginConfig => {
  const isExplicitEmptyObject = (v: unknown): boolean =>
    v !== undefined &&
    v !== null &&
    typeof v === 'object' &&
    !Array.isArray(v) &&
    Object.keys(v as Record<string, unknown>).length === 0

  const isExplicitEmptyArray = (v: unknown): boolean =>
    Array.isArray(v) && v.length === 0

  const convertResource = (
    input?: {
      cpu?: string
      memory?: string
    },
    origin?: { [key: string]: Quantity },
  ): { [key: string]: Quantity } | undefined => {
    if (!input && !origin) {
      return undefined
    }

    // keep resources the form does not edit (e.g. ephemeral-storage) and
    // their order
    const output: { [key: string]: Quantity } = {}
    const edited: { [key: string]: string | undefined } = {
      cpu: input?.cpu || undefined,
      memory: input?.memory || undefined,
    }
    for (const [k, v] of Object.entries(origin ?? {})) {
      if (k in edited) {
        if (edited[k]) output[k] = edited[k]!
      } else {
        output[k] = v
      }
    }
    for (const [k, v] of Object.entries(edited)) {
      if (v && !(k in output)) output[k] = v
    }

    if (Object.keys(output).length > 0) {
      return output
    }
    return isExplicitEmptyObject(origin) ? {} : undefined
  }

  const convertResources = (
    input?: resource,
    origin?: ResourceRequirements,
    clearResources?: boolean,
  ): ResourceRequirements | undefined => {
    if (clearResources === true) {
      return {}
    }
    if (!input && !origin) {
      return undefined
    }
    const output: ResourceRequirements = {
      ...origin,
      requests: convertResource(input?.requests, origin?.requests),
      limits: convertResource(input?.limits, origin?.limits),
    }
    if (!output.requests) delete output.requests
    if (!output.limits) delete output.limits
    if (Object.keys(output).length > 0) {
      return output
    }
    if (clearResources === false) {
      return undefined
    }
    // Preserve an explicitly empty `resources: {}` patch when clearResources
    // was not explicitly toggled off.
    return isExplicitEmptyObject(origin) ? {} : undefined
  }

  const convertRequiredBool = (
    value?: boolean,
    originValue?: boolean,
  ): boolean | undefined => {
    if (value) return true
    if (value === false && originValue === false) return false
    return undefined
  }

  const convertMountOptions = (
    input?: KeyValue[],
    origin?: string[],
  ): string[] | undefined => {
    if (!input || input.length === 0) {
      return isExplicitEmptyArray(origin) ? [] : undefined
    }
    const output: string[] = []
    input.forEach((item) => {
      if (item?.value) {
        output.push(item.value)
      }
    })
    if (output.length > 0) {
      return output
    }
    return isExplicitEmptyArray(origin) ? [] : undefined
  }

  const convertKeyValue = (
    input?: KeyValue[],
    origin?: { [name: string]: string },
  ): { [name: string]: string } | undefined => {
    if (!input || input.length === 0) {
      return isExplicitEmptyObject(origin) ? {} : undefined
    }
    const output: { [key: string]: string } = {}
    input.forEach((item) => {
      if (item?.key) {
        output[item.key] = item.value ?? ''
      }
    })
    if (Object.keys(output).length > 0) {
      return output
    }
    return isExplicitEmptyObject(origin) ? {} : undefined
  }

  const convertEnvs = (
    envs?: (EnvVar & { valueType?: EnvValueType })[],
    origin?: EnvVar[],
  ): EnvVar[] | undefined => {
    if (!envs || !envs.length) {
      return isExplicitEmptyArray(origin) ? [] : undefined
    }

    const output: EnvVar[] = []
    envs.forEach((env) => {
      if (!env?.name) return
      const { valueType, ...rest } = env
      if (valueType === 'unsupported') {
        output.push(rest)
      } else if (valueType === 'value' || !valueType) {
        const clean: EnvVar = { ...rest }
        delete clean.valueFrom
        output.push(clean)
      } else {
        const clean: EnvVar = { ...rest }
        delete clean.value
        const ref = rest.valueFrom?.[valueType]
        clean.valueFrom = ref ? { [valueType]: ref } : undefined
        if (!clean.valueFrom) delete clean.valueFrom
        output.push(clean)
      }
    })
    if (output.length > 0) {
      return output
    }
    return isExplicitEmptyArray(origin) ? [] : undefined
  }

  const convertPVCSelector = (
    input?: pvcSelector,
    origin?: OriginPVCSelector,
  ): OriginPVCSelector | undefined => {
    const matchExpressions =
      input?.matchExpressions && input.matchExpressions.length > 0
        ? input.matchExpressions
        : undefined
    const output = mergeWithOrigin<OriginPVCSelector>(
      origin,
      managedPVCSelectorKeys,
      {
        matchName: input?.matchName || undefined,
        matchStorageClassName: input?.matchStorageClassName || undefined,
        matchLabels: convertKeyValue(input?.matchLabels, origin?.matchLabels),
        matchExpressions,
      },
    )
    return Object.keys(output).length > 0 ? output : undefined
  }

  const convertCacheDir = (
    input?: MountPatchCacheDir[] | undefined,
    origin?: MountPatchCacheDir[],
  ): MountPatchCacheDir[] | undefined => {
    if (!input || input.length === 0) {
      return isExplicitEmptyArray(origin) ? [] : undefined
    }
    const output: MountPatchCacheDir[] = []
    input.forEach((item) => {
      if (!item || !item.type) return
      const next: MountPatchCacheDir = { ...item }
      switch (item.type) {
        case 'HostPath':
          delete next.name
          delete next.medium
          delete next.sizeLimit
          delete next.storageClassName
          delete next.storage
          delete next.accessModes
          if (!next.path) delete next.path
          output.push(next)
          break
        case 'PVC':
          delete next.path
          delete next.medium
          delete next.sizeLimit
          delete next.storageClassName
          delete next.storage
          delete next.accessModes
          if (!next.name) delete next.name
          output.push(next)
          break
        case 'EmptyDir':
          delete next.path
          delete next.name
          delete next.storageClassName
          delete next.storage
          delete next.accessModes
          if (!next.medium) delete next.medium
          if (!next.sizeLimit) delete next.sizeLimit
          output.push(next)
          break
        default:
          // Preserve Ephemeral or any future cacheDir type intact
          output.push(next)
          break
      }
    })
    if (output.length > 0) {
      return output
    }
    return isExplicitEmptyArray(origin) ? [] : undefined
  }

  const convertAnnotations = (
    input?: KeyValue[],
    origin?: { [name: string]: string },
    deleteDelay?: string,
    cleanCache?: TriState,
  ): { [name: string]: string } | undefined => {
    const custom: { [key: string]: string } = {}
    ;(input ?? []).forEach((item) => {
      if (item?.key) {
        custom[item.key] = item.value ?? ''
      }
    })

    const managed: { [key: string]: string } = {}
    const trimmedDelay = deleteDelay?.trim()
    if (trimmedDelay) {
      managed[DELETE_DELAY_ANNOTATION] = trimmedDelay
    }
    if (cleanCache === 'on') {
      managed[CLEAN_CACHE_ANNOTATION] = 'true'
    } else if (cleanCache === 'off') {
      managed[CLEAN_CACHE_ANNOTATION] = 'false'
    }

    const merged: { [key: string]: string } = { ...custom, ...managed }
    const output: { [key: string]: string } = {}
    for (const k of Object.keys(origin ?? {})) {
      if (k in merged) {
        output[k] = merged[k]
      }
    }
    for (const [k, v] of Object.entries(merged)) {
      if (!(k in output)) {
        output[k] = v
      }
    }

    if (Object.keys(output).length > 0) {
      return output
    }
    return isExplicitEmptyObject(origin) ? {} : undefined
  }

  const rawPatches = config.mountPodPatches?.map((rawPatch) => {
    const patch = rawPatch ?? {}
    const origin = patch._origin
    return mergeWithOrigin<OriginMountPodPatch>(origin, managedPatchKeys, {
      pvcSelector: convertPVCSelector(patch.pvcSelector, origin?.pvcSelector),
      ceMountImage: patch.ceMountImage || undefined,
      eeMountImage: patch.eeMountImage || undefined,
      imagePullPolicy: patch.imagePullPolicy || undefined,
      labels: convertKeyValue(patch.labels, origin?.labels),
      annotations: convertAnnotations(
        patch.annotations,
        origin?.annotations,
        patch.deleteDelay,
        patch.cleanCache,
      ),
      mountOptions: convertMountOptions(
        patch.mountOptions,
        origin?.mountOptions,
      ),
      env: convertEnvs(patch.env, origin?.env),
      resources: convertResources(
        patch.resources,
        origin?.resources,
        patch.clearResources,
      ),
      hostNetwork: fromTriState(patch.hostNetwork),
      hostPID: fromTriState(patch.hostPID),
      dnsPolicy: patch.dnsPolicy || undefined,
      terminationGracePeriodSeconds:
        patch.terminationGracePeriodSeconds ?? undefined,
      cacheDirs: convertCacheDir(patch.cacheDirs, origin?.cacheDirs),
    })
  })
  const patches =
    rawPatches && rawPatches.length > 0
      ? rawPatches
      : isExplicitEmptyArray(config._origin?.mountPodPatch)
        ? []
        : undefined

  const output = mergeWithOrigin<OriginConfig>(
    config._origin,
    managedConfigKeys,
    {
      // Serialize explicit false for enableNodeSelector so disabling it in YAML
      // overrides ENABLE_NODE_SELECTOR=1 in the driver loaders.
      enableNodeSelector:
        typeof config.enableNodeSelector === 'boolean'
          ? config.enableNodeSelector
          : undefined,
      enableKubeletListMountPod: convertRequiredBool(
        config.enableKubeletListMountPod,
        config._origin?.enableKubeletListMountPod,
      ),
      enableNativeSidecar: fromTriState(config.enableNativeSidecar),
      enableSetQuota: fromTriState(config.enableSetQuota),
      enableControllerSetQuota: fromTriState(config.enableControllerSetQuota),
      enableAutoRemoveRequestResources: fromTriState(
        config.enableAutoRemoveRequestResources,
      ),
      enableAutoAbortStuckMountPod: fromTriState(
        config.enableAutoAbortStuckMountPod,
      ),
      enableLazyUmountTarget: fromTriState(config.enableLazyUmountTarget),
      mountPodPatch: patches,
    },
  )
  // keep the (long) patch list after the switches for readability
  if (output.mountPodPatch) {
    const { mountPodPatch, ...rest } = output
    return { ...rest, mountPodPatch }
  }
  return output
}
