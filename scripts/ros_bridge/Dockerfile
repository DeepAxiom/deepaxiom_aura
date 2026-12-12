# A ROS 2 graph to test AURA's ROS projection against: turtlesim — a topic that
# reports a pose, a topic that takes a velocity, services, one action — behind
# rosbridge, with rosapi beside it as the standard launch file starts it.
#
#   docker build -t aura-ros-bridge scripts/ros_bridge
#   docker run --rm -p 127.0.0.1:9090:9090 aura-ros-bridge
#
# Used by CI's `ros` job and by the live tests in kernel/internal/rosbridge
# (AURA_ROSBRIDGE_URL=ws://127.0.0.1:9090). Last built against
# ros-jazzy-rosbridge-server 2.7.1 and ros-jazzy-turtlesim 1.8.4; the packages
# are not pinned, because the ROS archive keeps one version of each, so a
# rebuild tests whatever Jazzy ships that day.
FROM ros:jazzy-ros-core
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ros-jazzy-rosbridge-suite ros-jazzy-turtlesim \
 && rm -rf /var/lib/apt/lists/*
# turtlesim draws a window; offscreen is how it runs where there is no display.
ENV QT_QPA_PLATFORM=offscreen
COPY run.sh /run.sh
EXPOSE 9090
CMD ["bash", "/run.sh"]
