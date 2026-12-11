import { useAsync } from '@react-hookz/web'
import { ConfigMap } from 'kubernetes-types/core/v1'
import useSWR from 'swr'

import { PodDiffConfig, PVCWithPod } from '@/types/k8s.ts'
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
      ? `/api/v1/config/diff?nodeName=${node}&uniqueIds=${uniqueId}&pageSize=${size}&current=${currentPage}`
      : null,
  )
}
