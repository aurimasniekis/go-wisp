import { Anchor, type AnchorProps } from '@mantine/core'
import { createLink } from '@tanstack/react-router'
import { forwardRef, type ComponentPropsWithoutRef } from 'react'

const MantineAnchor = forwardRef<HTMLAnchorElement, AnchorProps & ComponentPropsWithoutRef<'a'>>((props, ref) => <Anchor ref={ref} {...props} />)
MantineAnchor.displayName = 'MantineAnchor'

/** A Mantine Anchor that is a typed router link (`to` and `params` are checked against the route tree). */
export const AnchorLink = createLink(MantineAnchor)
