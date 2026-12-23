import { notifications } from '@mantine/notifications'
import { errorMessage } from '@/components/ErrorAlert'

/** Toasts' close buttons are named for screen readers (Mantine leaves them unnamed). */
export const closeButtonProps = { 'aria-label': 'Dismiss notification' }

export const notifyOk = (message: string) => notifications.show({ color: 'location', message, closeButtonProps })
/** For what was to be shown once and came after its page was left: it stays until dismissed. */
export const notifyLost = (message: string) => notifications.show({ color: 'urgent', title: 'Not shown', message, autoClose: false, closeButtonProps })
export const notifyError = (e: unknown, title = 'Failed') => notifications.show({ color: 'urgent', title, message: errorMessage(e), closeButtonProps })
