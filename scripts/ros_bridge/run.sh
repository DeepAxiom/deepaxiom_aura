#!/bin/bash
source /opt/ros/jazzy/setup.bash
ros2 run turtlesim turtlesim_node &
exec ros2 launch rosbridge_server rosbridge_websocket_launch.xml
