import type { ModelQuotaWeights } from '@/types'

export const defaultQuotaWeights: ModelQuotaWeights = { pro: 1, ultra: 1 }
export const maxQuotaWeight = 1_000_000

export function quotaModelID(model: string): string {
  return model.replace(/^抗截断\//, '').replace(/^models\//, '')
}

export function quotaUnits(
  total: number,
  pro: number,
  ultra: number,
  weights: ModelQuotaWeights,
): number {
  return total - pro - ultra + pro * weights.pro + ultra * weights.ultra
}
