import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Stack from "@mui/material/Stack";
import Typography from "@mui/material/Typography";
import {
  FontFamilyMono,
  Spacing1,
  Spacing2,
  Spacing3,
  Spacing4,
} from "@wandelbots/design-tokens";
import { OpeninNewFilled } from "@wandelbots/icons/OpeninNewFilled";
import { RobotArm } from "@wandelbots/icons/RobotArm";
import { ElevationCard, SecondaryButton, StatusChip } from "@wandelbots/mui";
import type {
  MotionGroupState,
  RobotControllerState,
} from "@wandelbots/nova-js/v2";
import { AppHeader } from "@wandelbots/wandelbots-js-react-components/core";
import Image from "next/image";
import type { ReactNode } from "react";
import { appColors } from "@/appColors.ts";
import { useControllerState } from "@/hooks/useControllerState.ts";
import { useMotionGroupDescription } from "@/hooks/useMotionGroupDescription.ts";
import { env } from "@/runtimeEnv.ts";
import logo from "./wandelbots-nova-logo.svg";

/**
 * The first page of a new app: the live data of a robot, built with the parts
 * of the design system. Replace it with your app in `NovaAppMain.tsx`.
 */
export const StartPage = ({
  controller,
}: {
  controller: string | undefined;
}) => {
  return (
    <>
      <Header />
      <Stack
        component="main"
        sx={{ flexGrow: 1, alignItems: "center", gap: Spacing4, p: Spacing4 }}
      >
        {/* In the middle of the space above the next steps */}
        <Box sx={{ my: "auto", width: "100%", maxWidth: "sm" }}>
          <RobotCard controller={controller} />
        </Box>
        <NextStepsCard />
      </Stack>
    </>
  );
};

const Header = () => {
  return (
    <Box sx={{ position: "relative" }}>
      <AppHeader
        appIcon={<RobotArm color={appColors.icon} />}
        appName="NOVA app"
      />
      <Stack
        sx={{
          position: "absolute",
          insetBlock: 0,
          right: Spacing4,
          justifyContent: "center",
        }}
      >
        <Image src={logo} alt="Wandelbots NOVA" width={179} height={16} />
      </Stack>
    </Box>
  );
};

const RobotCard = ({ controller }: { controller: string | undefined }) => {
  return (
    <Card title="Robot">
      {controller ? (
        <RobotState controller={controller} />
      ) : (
        <Alert
          severity="info"
          action={
            <SecondaryButton href={`${getNovaUrl()}/settings`}>
              Open settings
            </SecondaryButton>
          }
        >
          This cell has no robots
        </Alert>
      )}
    </Card>
  );
};

const RobotState = ({ controller }: { controller: string }) => {
  const { controllerState, error } = useControllerState(controller);
  const motionGroup = controllerState?.motion_groups[0];

  return (
    <Stack sx={{ gap: Spacing2 }}>
      <Row label="Robot controller">{controller}</Row>
      <Row label="Connection">
        <ConnectionChip mode={controllerState?.mode} error={error} />
      </Row>
      {motionGroup && (
        <>
          <Row label="Motion group">{motionGroup.motion_group}</Row>
          <JointPositions controller={controller} motionGroup={motionGroup} />
        </>
      )}
    </Stack>
  );
};

const ConnectionChip = ({
  mode,
  error,
}: {
  mode: RobotControllerState["mode"] | undefined;
  error: unknown;
}) => {
  if (error) {
    return <StatusChip color="error">No connection</StatusChip>;
  }
  // NOVA also sends a state while it connects to the robot controller
  if (!mode || mode === "MODE_INITIALIZING") {
    return <StatusChip color="primary">Connecting</StatusChip>;
  }
  return <StatusChip color="success">Connected</StatusChip>;
};

const JointPositions = ({
  controller,
  motionGroup,
}: {
  controller: string;
  motionGroup: MotionGroupState;
}) => {
  const { description, error } = useMotionGroupDescription(
    controller,
    motionGroup.motion_group,
  );

  if (error) {
    return <Alert severity="error">Can't load the joints of the robot</Alert>;
  }

  return motionGroup.joint_position.map((position, index) => {
    const label = `Joint ${index + 1}`;
    const type = description?.dh_parameters?.[index]?.type;
    return (
      <Row key={label} label={label}>
        {/* The unit of the value is not known before the description is here */}
        {description && formatJointPosition(position, type)}
      </Row>
    );
  });
};

/**
 * NOVA gives the position of a linear joint in mm, and the angle of all other
 * joints in rad.
 */
function formatJointPosition(position: number, type: string | undefined) {
  return type === "PRISMATIC_JOINT"
    ? `${position.toFixed(1)} mm`
    : `${((position * 180) / Math.PI).toFixed(1)}°`;
}

const NextStepsCard = () => {
  return (
    <Card title="Next steps">
      <Stack
        direction={{ xs: "column", lg: "row" }}
        sx={{
          alignItems: { lg: "center" },
          gap: Spacing3,
          justifyContent: "space-between",
        }}
      >
        <Stack sx={{ gap: Spacing1 }}>
          <Typography variant="body2">
            Build your app in <Code>src/app/NovaAppMain.tsx</Code>. It replaces
            this page.
          </Typography>
          <Typography variant="body2">
            Use the colors, fonts, icons, and parts of the design system. Colors
            that only your app has belong in <Code>src/appColors.ts</Code>.
          </Typography>
        </Stack>
        <Stack
          direction="row"
          sx={{ flexWrap: "wrap", flexShrink: 0, gap: Spacing1 }}
        >
          <LinkButton href="https://wandelbotsgmbh.github.io/nova-design-system/">
            Design system
          </LinkButton>
          <LinkButton href="https://wandelbotsgmbh.github.io/wandelbots-js-react-components/">
            Robot components
          </LinkButton>
          <LinkButton href="https://docs.wandelbots.com/">
            NOVA documentation
          </LinkButton>
          <LinkButton href={getNovaUrl() || "/"}>NOVA home screen</LinkButton>
        </Stack>
      </Stack>
    </Card>
  );
};

const Card = ({ title, children }: { title: string; children: ReactNode }) => {
  return (
    <ElevationCard component="section" sx={{ width: "100%", p: Spacing3 }}>
      <Stack sx={{ gap: Spacing3 }}>
        <Typography component="h2" variant="h6">
          {title}
        </Typography>
        {children}
      </Stack>
    </ElevationCard>
  );
};

const Row = ({ label, children }: { label: string; children: ReactNode }) => {
  return (
    <Box
      sx={{
        display: "grid",
        gridTemplateColumns: "1fr 2fr",
        alignItems: "center",
        gap: Spacing2,
      }}
    >
      <Typography variant="body2" color="text.secondary">
        {label}
      </Typography>
      <Typography component="div" variant="body2">
        {children}
      </Typography>
    </Box>
  );
};

const Code = ({ children }: { children: string }) => {
  return (
    <Box component="code" sx={{ fontFamily: FontFamilyMono }}>
      {children}
    </Box>
  );
};

const LinkButton = ({ href, children }: { href: string; children: string }) => {
  return (
    <SecondaryButton
      component="a"
      href={href}
      target="_blank"
      rel="noreferrer"
      startIcon={<OpeninNewFilled size="1em" aria-hidden />}
    >
      {children}
    </SecondaryButton>
  );
};

/** Empty on an instance: there, the app and NOVA have the same address */
function getNovaUrl() {
  return env.NOVA_DEV_INSTANCE_URL || "";
}
