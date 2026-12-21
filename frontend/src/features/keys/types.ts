export interface KeyRecord {
  id: string
  name: string
  masked: string
  realm: string
  models: string[]
  accounts: string[]
  concurrencyLimit: number | null
  enabled: boolean
  createdAt: string
  deletedAt: string
}
