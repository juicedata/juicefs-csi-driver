import { useAsync } from '@react-hookz/web'
import { ConfigMap } from 'kubernetes-types/core/v1'
import useSWR from 'swr'

import {
  MountPodDiffResponse,
  OriginMountPodPatch,
  OriginPVCSelector,
  PodDiffConfig,
  PVCBasicInfo,
  PVCWithPod,
} from '@/types/k8s.ts'
import { apiFetch } from '@/utils'

export function useConfig() {
  return useSWR<ConfigMap>(`/api/v1/config`)
}

export function useConfigPVC() {
  return useSWR<PVCWithPod[][]>(`/api/v1/config/pvcs`)
}

export function useConfigPVCSelector() {
  return useAsync(async (config: ConfigMap) => {
    return apiFetch<PVCWithPod[][]>('/api/v1/config/pvcs/selector', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
      },
      body: JSON.stringify(config),
    })
  })
}

export function useUpdateConfig() {
  return useAsync(async (config: ConfigMap) => {
    return apiFetch('/api/v1/config', {
      method: 'PUT',
      headers: {
        'Content-Type': 'application/json',
      },
      body: JSON.stringify(config),
    })
  })
}

export type MountImageTag = {
  name: string
  image: string
  lastUpdated?: string
}

export type MountImageTagsResponse = {
  repository: string
  tags: MountImageTag[]
  unavailable?: boolean
}

export function useMountImageTags(
  edition: 'ce' | 'ee',
  query: string,
  enabled: boolean,
) {
  const params = new URLSearchParams({ edition })
  if (query) {
    params.set('q', query)
  }
  return useSWR<MountImageTagsResponse>(
    enabled ? `/api/v1/images/mount-tags?${params.toString()}` : null,
    {
      revalidateOnFocus: false,
      shouldRetryOnError: false,
      keepPreviousData: true,
      onError: () => {},
    },
  )
}

export type ConfigPreviewRequest = {
  configYaml?: string
  pvcNamespace: string
  pvcName: string
  nodeName?: string
}

export type MatchedPatchInfo = {
  index: number
  pvcSelector?: OriginPVCSelector
  nodeSelector?: {
    matchLabels?: { [key: string]: string }
    matchExpressions?: Array<{ key: string; operator: string; values?: string[] }>
  }
  fields?: string[]
}

export type FieldSource = {
  field: string
  patchIndex: number
  contributors?: number[]
  overridden?: number[]
  mode: 'replace' | 'merge' | 'append'
}

export type ConfigPreviewResponse = {
  pvc: PVCBasicInfo
  storageClass?: string
  pvcLabels?: { [key: string]: string }
  nodeName?: string
  nodeLabels?: { [key: string]: string }
  totalPatches: number
  matchedPatches: MatchedPatchInfo[]
  skippedByNode?: number[]
  effectivePatch: OriginMountPodPatch
  effectiveYaml: string
  fieldSources: FieldSource[]
}

export function useConfigPreview() {
  return useAsync(async (req: ConfigPreviewRequest) => {
    return apiFetch<ConfigPreviewResponse>('/api/v1/config/preview', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
      },
      body: JSON.stringify(req),
    })
  })
}

export function useConfigDiff(
  nodeName: string,
  uniqueId: string,
  pageSize?: number,
  current?: number,
  enabled: boolean = true,
) {
  const size = pageSize || 20
  const currentPage = current || 1
  const node = nodeName === 'All Nodes' ? '' : nodeName

  return useSWR<{
    total: number
    pods: PodDiffConfig[]
  }>(
    enabled
      ? `/api/v1/config/diff?nodeName=${encodeURIComponent(node)}&uniqueIds=${encodeURIComponent(uniqueId)}&pageSize=${size}&current=${currentPage}`
      : null,
  )
}

export function useMountPodDiff(
  namespace?: string,
  name?: string,
  enabled: boolean = true,
) {
  return useSWR<MountPodDiffResponse>(
    enabled && namespace && name
      ? `/api/v1/pod/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/diff`
      : null,
    {
      revalidateOnFocus: false,
      revalidateOnMount: true,
      revalidateIfStale: true,
      dedupingInterval: 0,
    },
  )
}
